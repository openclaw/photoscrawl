package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openclaw/crawlkit/store"
)

const recoveryPending = "recovery_pending:"
const recoveryDone = "recovery_done:"

type RecoveryReservation struct {
	Version   int       `json:"version"`
	Database  string    `json:"database"`
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
	Count     int       `json:"count"`
}

type ReserveClassificationOptions struct {
	IDsFile, Output string
	Duration        time.Duration
	Now             func() time.Time
}
type ReservationResult struct {
	Manifest  string    `json:"manifest"`
	Reserved  int       `json:"reserved"`
	ExpiresAt time.Time `json:"expires_at"`
}

func ReserveClassification(ctx context.Context, paths Paths, opts ReserveClassificationOptions) (ReservationResult, error) {
	if opts.IDsFile == "" || opts.Output == "" {
		return ReservationResult{}, errors.New("--ids-file and --output are required")
	}
	if opts.Duration <= 0 || opts.Duration > time.Hour {
		return ReservationResult{}, errors.New("reservation duration must be positive and at most 1h")
	}
	ids, err := readRecoverySelection(opts.IDsFile)
	if err != nil {
		return ReservationResult{}, err
	}
	if len(ids) == 0 || len(ids) > 1000 {
		return ReservationResult{}, errors.New("reserve between 1 and 1000 explicit failed assets")
	}
	filename, err := recoveryDatabasePath(paths.Database)
	if err != nil {
		return ReservationResult{}, err
	}
	token, err := newClassificationClaimOwner()
	if err != nil {
		return ReservationResult{}, err
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	reservation := RecoveryReservation{Version: 1, Database: filename, Owner: "recovery:" + token, ExpiresAt: now.Add(opts.Duration), Count: len(ids)}
	db, err := openRecoveryArchive(ctx, filename)
	if err != nil {
		return ReservationResult{}, err
	}
	defer db.Close()
	file, publish, cleanup, err := createPrivateManifest(opts.Output)
	if err != nil {
		return ReservationResult{}, err
	}
	defer cleanup()
	var published bool
	var manifestInfo os.FileInfo
	err = db.WithTx(ctx, func(tx *sql.Tx) error {
		seen := map[string]bool{}
		for _, id := range ids {
			var queueID string
			var matches int
			err := tx.QueryRowContext(ctx, `select count(*),coalesce(min(q.id),'') from classification_queue q join asset a on a.id=q.asset_id where (a.id=? or a.local_identifier=?) and a.deleted_at is null`, id, id).Scan(&matches, &queueID)
			if err != nil || matches != 1 {
				return errors.New("selected asset does not have an eligible queue row")
			}
			if seen[queueID] {
				return errors.New("selection repeats an asset")
			}
			seen[queueID] = true
			result, err := tx.ExecContext(ctx, `update classification_queue set state=?||state,claim_owner=?,claim_expires_at=? where id=? and state in ('content_failed','content_unavailable') and (claim_owner='' or claim_expires_at is null or julianday(claim_expires_at)<=julianday(?))`, recoveryPending, reservation.Owner, reservation.ExpiresAt.Format(time.RFC3339Nano), queueID, now.Format(time.RFC3339Nano))
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("selection contains an active claim or non-failed asset")
			}
		}
		if err := json.NewEncoder(file).Encode(reservation); err != nil {
			return err
		}
		if err := file.Sync(); err != nil {
			return err
		}
		manifestInfo, err = file.Stat()
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		if err := publish(); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err != nil {
		if published {
			if info, statErr := os.Stat(opts.Output); statErr == nil && os.SameFile(info, manifestInfo) {
				err = errors.Join(err, os.Remove(opts.Output))
			}
		}
		return ReservationResult{}, err
	}
	return ReservationResult{Manifest: opts.Output, Reserved: len(ids), ExpiresAt: reservation.ExpiresAt}, nil
}

func recoveryDatabasePath(path string) (string, error) {
	p, err := archiveFilename(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

func openRecoveryArchive(ctx context.Context, path string) (*store.Store, error) {
	return openArchiveStoreWithValidation(ctx, path, func(db *sql.DB) error {
		present, err := archiveTablesPresent(ctx, db)
		if err != nil {
			return err
		}
		if !present {
			return errors.New("recovery requires an existing photoscrawl archive")
		}
		return nil
	})
}

func loadRecoveryReservation(path, database string) (reservation RecoveryReservation, returnErr error) {
	restore, err := localResourceGuard()
	if err != nil {
		return reservation, err
	}
	defer func() { returnErr = errors.Join(returnErr, restore()) }()
	info, err := os.Lstat(path)
	if err != nil {
		return reservation, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return reservation, errors.New("reservation manifest must be a private regular file under 4096 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return reservation, err
	}
	defer file.Close()
	if err := verifyPrivateFile(file); err != nil {
		return reservation, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return reservation, errors.New("reservation manifest changed identity")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reservation); err != nil {
		return reservation, errors.New("invalid reservation manifest")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return reservation, errors.New("invalid reservation manifest trailer")
	}
	filename, err := recoveryDatabasePath(database)
	if err != nil {
		return reservation, err
	}
	token := strings.TrimPrefix(reservation.Owner, "recovery:")
	if reservation.Version != 1 || reservation.Database != filename || !strings.HasPrefix(reservation.Owner, "recovery:") || len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" || reservation.ExpiresAt.IsZero() || reservation.Count < 1 || reservation.Count > 1000 {
		return reservation, errors.New("reservation manifest does not match this archive or protocol")
	}
	return reservation, nil
}

// Cleanup is transactional: invalidated workers cannot write after the ownership
// change, and the released count is returned only after commit succeeds.
func ReleaseClassificationReservation(ctx context.Context, paths Paths, manifest string) (int64, error) {
	reservation, err := loadRecoveryReservation(manifest, paths.Database)
	if err != nil {
		return 0, err
	}
	db, err := openRecoveryArchive(ctx, paths.Database)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var count int64
	err = db.WithTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `update classification_queue set state=case when state GLOB 'recovery_pending:*' then substr(state,18) else substr(state,15) end,claim_owner='',claim_expires_at=null where (claim_owner=? or claim_owner like ? ) and (state GLOB 'recovery_pending:*' or state GLOB 'recovery_done:*')`, reservation.Owner, reservation.Owner+":worker:%")
		if err != nil {
			return err
		}
		count, err = result.RowsAffected()
		return err
	})
	return count, err
}

func expireClassificationReservations(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `update classification_queue set state=case when state GLOB 'recovery_pending:*' then substr(state,18) else substr(state,15) end,claim_owner='',claim_expires_at=null where (state GLOB 'recovery_pending:*' or state GLOB 'recovery_done:*') and julianday(claim_expires_at)<=julianday(?)`, now.Format(time.RFC3339Nano))
	return err
}

func claimReservedInput(ctx context.Context, tx *sql.Tx, reservation RecoveryReservation, worker string, now time.Time) (*classifyInput, error) {
	if !now.Before(reservation.ExpiresAt) {
		return nil, nil
	}
	var queueID string
	err := tx.QueryRowContext(ctx, `update classification_queue set claim_owner=? where id=(select q.id from classification_queue q join asset a on a.id=q.asset_id where q.claim_owner=? and q.state GLOB 'recovery_pending:*' and julianday(q.claim_expires_at)>julianday(?) and a.deleted_at is null order by q.id limit 1) returning id`, worker, reservation.Owner, now.Format(time.RFC3339Nano)).Scan(&queueID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return loadClaimedClassifyInput(ctx, tx, queueID, worker)
}

func preserveReservationResult(ctx context.Context, tx *sql.Tx, input classifyInput, reservation RecoveryReservation) error {
	_, err := tx.ExecContext(ctx, `update classification_queue set state=?||state,claim_owner=? where id=? and claim_owner=?`, recoveryDone, reservation.Owner, input.QueueID, input.ClaimOwner)
	return err
}

func returnReservedClaims(db *sql.DB, reservation RecoveryReservation, worker string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := db.ExecContext(ctx, `update classification_queue set claim_owner=? where claim_owner=? and state GLOB 'recovery_pending:*'`, reservation.Owner, worker)
	return err
}

func readRecoverySelection(path string) (ids []string, returnErr error) {
	restore, err := localResourceGuard()
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, restore()) }()
	return readUploadSelection(path)
}
