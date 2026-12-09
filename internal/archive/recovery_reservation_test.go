package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openclaw/photoscrawl/internal/photos"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func reservationFixture(t *testing.T) (Paths, string, string) {
	t.Helper()
	requirePrivateManifestStorage(t)
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	assets := []photos.Asset{}
	for _, id := range []string{"recovery-a", "recovery-b"} {
		assets = append(assets, photos.Asset{LocalIdentifier: id, MediaType: "image", Resources: []photos.Resource{{SourceIdentifier: id, Type: "photo", UTI: "public.jpeg", LocalPath: writeModelTestImage(t), AvailableLocally: true}}})
	}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "fake", AuthorizationStatus: "authorized", Assets: assets}}}); err != nil {
		t.Fatal(err)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.DB().Exec(`update classification_queue set state='content_failed',reason='synthetic_failure'`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	ids := filepath.Join(root, "ids.json")
	if err := os.WriteFile(ids, []byte(`["recovery-a","recovery-b"]`), 0600); err != nil {
		t.Fatal(err)
	}
	return paths, ids, filepath.Join(root, "reservation.json")
}

func TestReservationRejectsAmbiguousSelection(t *testing.T) {
	paths, ids, manifest := reservationFixture(t)
	db, err := openArchiveStore(context.Background(), paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var assetID string
	if err := db.DB().QueryRow(`select id from asset where local_identifier='recovery-a'`).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().Exec(`update asset set local_identifier=? where local_identifier='recovery-b'`, assetID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	selection, _ := json.Marshal([]string{assetID})
	if err := os.WriteFile(ids, selection, 0600); err != nil {
		t.Fatal(err)
	}
	before := recoveryQueueStates(t, paths)
	if _, err := ReserveClassification(context.Background(), paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: time.Hour}); err == nil {
		t.Fatal("reserved an ambiguous asset ID")
	}
	if got := recoveryQueueStates(t, paths); got != before {
		t.Fatalf("ambiguous selection changed queue: %s", got)
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatalf("ambiguous selection published manifest: %v", err)
	}
}

func TestReservationRejectsDuplicateAliasesAndActiveClaims(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var assetID string
	if err := db.DB().QueryRow(`select id from asset where local_identifier='recovery-a'`).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	before := recoveryQueueStates(t, paths)
	for _, selection := range [][]string{{"recovery-a", "recovery-a"}, {"recovery-a", assetID}} {
		data, _ := json.Marshal(selection)
		if err := os.WriteFile(ids, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReserveClassification(ctx, paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: time.Hour}); err == nil {
			t.Fatal("accepted duplicate aliases")
		}
		if got := recoveryQueueStates(t, paths); got != before {
			t.Fatalf("partial reservation remained: %s", got)
		}
	}
	if _, err := db.DB().Exec(`update classification_queue set claim_owner='active-fixture',claim_expires_at=? where asset_id=?`, time.Now().Add(time.Hour).Format(time.RFC3339Nano), assetID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ids, []byte(`["recovery-b","recovery-a"]`), 0600); err != nil {
		t.Fatal(err)
	}
	before = recoveryQueueStates(t, paths)
	if _, err := ReserveClassification(ctx, paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: time.Hour}); err == nil {
		t.Fatal("accepted an active claim")
	}
	if got := recoveryQueueStates(t, paths); got != before {
		t.Fatalf("partial selection stole a claim: %s", got)
	}
}
func reserveFixture(t *testing.T, paths Paths, ids, manifest string, now time.Time) {
	t.Helper()
	_, err := ReserveClassification(context.Background(), paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
}
func recoveryQueueStates(t *testing.T, paths Paths) string {
	t.Helper()
	db, err := openArchiveReadOnly(context.Background(), paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.DB().Query(`select state,claim_owner from classification_queue order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var state, owner string
		if err := rows.Scan(&state, &owner); err != nil {
			t.Fatal(err)
		}
		states = append(states, state+"/"+owner)
	}
	return strings.Join(states, " ")
}
func TestReservationTransactionAndLifecycle(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	now := time.Now().UTC()
	before := recoveryQueueStates(t, paths)
	if err := os.WriteFile(ids, []byte(`["recovery-a","missing"]`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReserveClassification(ctx, paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: time.Hour}); err == nil {
		t.Fatal("accepted partial selection")
	}
	if recoveryQueueStates(t, paths) != before {
		t.Fatal("partial reservation mutated queue")
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatal("kept failed manifest")
	}
	_ = os.WriteFile(ids, []byte(`["recovery-a","recovery-b"]`), 0600)
	reserveFixture(t, paths, ids, manifest, now)
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	// The released ordinary selector cannot consume reserved work.
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		input, err := claimClassifyInput(ctx, tx, "older-client", now, true, true)
		if input != nil {
			t.Fatal("older selector consumed reservation")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": `{"scene_summary":"Synthetic."}`}}}})
	}))
	defer server.Close()
	result, err := Classify(ctx, paths, ClassifyOptions{All: true, ReservationFile: manifest, LocalModel: "fixture", LocalModelAPI: "openai", LocalModelURL: server.URL})
	if err != nil || result.ContentClassified != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if !strings.Contains(recoveryQueueStates(t, paths), "recovery_done:content_classified") {
		t.Fatal("results not reserved")
	}
	n, err := ReleaseClassificationReservation(ctx, paths, manifest)
	if err != nil || n != 2 {
		t.Fatalf("cleanup=%d %v", n, err)
	}
	if strings.Contains(recoveryQueueStates(t, paths), "recovery:") {
		t.Fatal("cleanup left ownership")
	}
	n, err = ReleaseClassificationReservation(ctx, paths, manifest)
	if err != nil || n != 0 {
		t.Fatal("cleanup not idempotent")
	}
}
func TestReservationCancellationAndExpiry(t *testing.T) {
	paths, ids, manifest := reservationFixture(t)
	now := time.Now().UTC()
	reserveFixture(t, paths, ids, manifest, now)
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { cancel(); w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	_, err := Classify(ctx, paths, ClassifyOptions{ReservationFile: manifest, LocalModel: "fixture", LocalModelAPI: "openai", LocalModelURL: server.URL})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	states := recoveryQueueStates(t, paths)
	if strings.Contains(states, ":worker:") || !strings.Contains(states, "recovery_pending:content_failed") {
		t.Fatal(states)
	}
	db, err := openArchiveStore(context.Background(), paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WithTx(context.Background(), func(tx *sql.Tx) error {
		return expireClassificationReservations(context.Background(), tx, now.Add(2*time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(recoveryQueueStates(t, paths), "recovery") {
		t.Fatal("expiry stranded reservation")
	}
}
func TestReservationCleanupInvalidatesInFlightResult(t *testing.T) {
	paths, ids, manifest := reservationFixture(t)
	now := time.Now().UTC()
	reserveFixture(t, paths, ids, manifest, now)
	reservation, err := loadRecoveryReservation(manifest, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openArchiveStore(context.Background(), paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var input *classifyInput
	err = db.WithTx(context.Background(), func(tx *sql.Tx) error {
		var e error
		input, e = claimReservedInput(context.Background(), tx, reservation, reservation.Owner+":worker:fixture", now)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReleaseClassificationReservation(context.Background(), paths, manifest); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(context.Background(), func(tx *sql.Tx) error {
		current, err := lockCurrentClassificationClaim(context.Background(), tx, *input, now)
		if current {
			t.Fatal("cleanup left result write authority")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
func TestReservationClassifierProcess(t *testing.T) {
	if os.Getenv("PHOTOSCRAWL_RESERVATION_TEST_PROCESS") != "1" {
		return
	}
	result, err := Classify(context.Background(), Paths{Database: os.Getenv("PHOTOSCRAWL_TEST_DB")}, ClassifyOptions{All: true, ReservationFile: os.Getenv("PHOTOSCRAWL_TEST_RESERVATION"), LocalModel: "fixture", LocalModelAPI: "openai", LocalModelURL: os.Getenv("PHOTOSCRAWL_TEST_URL")})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("processed=%d\n", result.Processed)
}
func TestReservationConcurrentProcesses(t *testing.T) {
	paths, ids, manifest := reservationFixture(t)
	reserveFixture(t, paths, ids, manifest, time.Now().UTC())
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"scene_summary":"Synthetic."}`}}}})
	}))
	defer server.Close()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(reservation string) *exec.Cmd {
		cmd := exec.Command(binary, "-test.run=^TestReservationClassifierProcess$", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), "PHOTOSCRAWL_RESERVATION_TEST_PROCESS=1", "PHOTOSCRAWL_TEST_DB="+paths.Database, "PHOTOSCRAWL_TEST_RESERVATION="+reservation, "PHOTOSCRAWL_TEST_URL="+server.URL)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	first, second := start(manifest), start(manifest)
	defer func() { _ = first.Process.Kill(); _ = second.Process.Kill() }()
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(15 * time.Second):
			close(release)
			t.Fatal("reserved workers did not claim distinct rows")
		}
	}
	ordinary := start("")
	if err := ordinary.Wait(); err != nil {
		close(release)
		t.Fatal(err)
	}
	select {
	case <-entered:
		close(release)
		t.Fatal("ordinary process entered cohort")
	default:
	}
	close(release)
	if err := first.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(); err != nil {
		t.Fatal(err)
	}
	if n, err := ReleaseClassificationReservation(context.Background(), paths, manifest); err != nil || n != 2 {
		t.Fatalf("cleanup=%d %v", n, err)
	}
}

func TestReservationRecrawlInvalidatesOwnership(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	now := time.Now().UTC()
	reserveFixture(t, paths, ids, manifest, now)
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var library string
	if err := db.DB().QueryRow(`select library_path from source_library limit 1`).Scan(&library); err != nil {
		t.Fatal(err)
	}
	reservation, err := loadRecoveryReservation(manifest, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var input *classifyInput
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		input, err = claimReservedInput(ctx, tx, reservation, reservation.Owner+":worker:fixture", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "fake", AuthorizationStatus: "authorized", Assets: []photos.Asset{{LocalIdentifier: "recovery-a", MediaType: "image", Width: 123}, {LocalIdentifier: "recovery-b", MediaType: "image", Width: 123}}}}}); err != nil {
		t.Fatal(err)
	}
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		valid, err := lockCurrentClassificationClaim(ctx, tx, *input, now)
		if valid {
			t.Fatal("recrawl retained stale write authority")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := ReleaseClassificationReservation(ctx, paths, manifest); err != nil || n != 0 {
		t.Fatalf("cleanup touched new inputs: %d %v", n, err)
	}
}

func TestReservationRejectsInvalidSettingsAndFailedCleanup(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	before := recoveryQueueStates(t, paths)
	for _, duration := range []time.Duration{0, -time.Second, 2 * time.Hour} {
		if _, err := ReserveClassification(ctx, paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest, Duration: duration}); err == nil {
			t.Fatal("accepted duration")
		}
	}
	if recoveryQueueStates(t, paths) != before {
		t.Fatal("invalid settings mutated queue")
	}
	reserveFixture(t, paths, ids, manifest, time.Now().UTC())
	if err := os.Chmod(manifest, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Classify(ctx, paths, ClassifyOptions{ReservationFile: manifest, LocalModel: "fixture"}); err == nil {
		t.Fatal("accepted public manifest")
	}
	_ = os.Chmod(manifest, 0600)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ReleaseClassificationReservation(cancelled, paths, manifest); err == nil {
		t.Fatal("claimed cancelled cleanup succeeded")
	}
	if !strings.Contains(recoveryQueueStates(t, paths), "recovery_pending:") {
		t.Fatal("failed cleanup released reservation")
	}
	if _, err := ReleaseClassificationReservation(ctx, paths, manifest); err != nil {
		t.Fatal(err)
	}
}

func TestReservationRequiresProtocolOwnerPrefix(t *testing.T) {
	paths, ids, manifest := reservationFixture(t)
	reserveFixture(t, paths, ids, manifest, time.Now().UTC())
	reservation, err := loadRecoveryReservation(manifest, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	reservation.Owner = strings.TrimPrefix(reservation.Owner, "recovery:")
	data, err := json.Marshal(reservation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRecoveryReservation(manifest, paths.Database); err == nil {
		t.Fatal("accepted an ordinary claim owner as a reservation")
	}
}

func TestReservationPreservesUnattemptedDownload(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.DB().Exec(`update asset_resource set local_path='',available_locally=0,needs_download=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().Exec(`update classification_queue set needs_download=1`); err != nil {
		t.Fatal(err)
	}
	reserveFixture(t, paths, ids, manifest, time.Now().UTC())
	result, err := Classify(ctx, paths, ClassifyOptions{All: true, ReservationFile: manifest, LocalModel: "fixture", LocalModelAPI: "openai"})
	if err != nil || result.LocalModelHTTPRequestAttempts != 0 || result.WaitingForLocalContent != 2 || result.Processed != 0 {
		t.Fatalf("unattempted=%+v %v", result, err)
	}
	states := recoveryQueueStates(t, paths)
	if strings.Count(states, "recovery_pending:content_failed") != 2 || strings.Contains(states, ":worker:") {
		t.Fatal(states)
	}
	reservation, err := loadRecoveryReservation(manifest, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		input, err := claimReservedInput(ctx, tx, reservation, reservation.Owner+":worker:capable", time.Now().UTC())
		if input == nil {
			t.Error("next worker cannot claim unattempted failure")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := ReleaseClassificationReservation(ctx, paths, manifest); err != nil || n != 2 {
		t.Fatalf("release=%d %v", n, err)
	}
	if strings.Count(recoveryQueueStates(t, paths), "content_failed/") != 2 {
		t.Fatal("lost original failure state")
	}
}

func TestReservationExpiryFinalizesCommittedWork(t *testing.T) {
	ctx := context.Background()
	paths, ids, manifest := reservationFixture(t)
	now := time.Now().UTC()
	reserveFixture(t, paths, ids, manifest, now)
	var clock atomic.Int64
	clock.Store(now.UnixNano())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			clock.Store(now.Add(2 * time.Hour).UnixNano())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": `{"scene_summary":"Synthetic."}`}}}})
	}))
	defer server.Close()
	result, err := Classify(ctx, paths, ClassifyOptions{All: true, ReservationFile: manifest, LocalModel: "fixture", LocalModelAPI: "openai", LocalModelURL: server.URL, Now: func() time.Time { return time.Unix(0, clock.Load()).UTC() }})
	if err != nil || result.ContentClassified != 1 || requests.Load() != 2 {
		t.Fatalf("expiry=%+v %v requests=%d", result, err, requests.Load())
	}
	db, err := openArchiveReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.DB().QueryRow(`select count(*) from model_run where id=?`, result.ModelRunID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("missing final model run: %d %v", count, err)
	}
	if !strings.Contains(recoveryQueueStates(t, paths), "recovery_done:content_classified") {
		t.Fatal("lost committed result")
	}
	if _, err := Classify(ctx, paths, ClassifyOptions{ReservationFile: manifest, LocalModel: "fixture", Now: func() time.Time { return now.Add(2 * time.Hour) }}); err == nil {
		t.Fatal("accepted already-expired reservation")
	}
}

func TestReservationPreservesFailedPreview(t *testing.T) {
	for _, failure := range []error{errors.New("synthetic export failure"), context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			ctx := context.Background()
			paths, ids, manifest := reservationFixture(t)
			db, err := openArchiveStore(ctx, paths.Database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.DB().Exec(`update asset_resource set local_path='',available_locally=0,needs_download=1`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB().Exec(`update classification_queue set needs_download=1`); err != nil {
				t.Fatal(err)
			}
			reserveFixture(t, paths, ids, manifest, time.Now().UTC())
			before := recoveryQueueStates(t, paths)
			var timestamp string
			if err := db.DB().QueryRow(`select group_concat(updated_at) from classification_queue`).Scan(&timestamp); err != nil {
				t.Fatal(err)
			}
			result, err := Classify(ctx, paths, ClassifyOptions{All: true, ReservationFile: manifest, LocalModel: "fixture", LocalModelAPI: "openai", AllowICloudDownloads: true, previewExporter: func(context.Context, string, string, int, bool) error { return failure }})
			if err != nil || result.ICloudPreviewDownloadFailures != 2 || result.LocalModelHTTPRequestAttempts != 0 || result.Processed != 0 {
				t.Fatalf("failed preview=%+v %v", result, err)
			}
			if after := recoveryQueueStates(t, paths); after != before {
				t.Fatalf("consumed failed preview: %s", after)
			}
			var after string
			if err := db.DB().QueryRow(`select group_concat(updated_at) from classification_queue`).Scan(&after); err != nil || after != timestamp {
				t.Fatalf("reset failure cooldown: %s %v", after, err)
			}
		})
	}
}

func TestReservationRequiresExistingArchive(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty=%t", empty), func(t *testing.T) {
			ctx := context.Background()
			paths, ids, manifest := reservationFixture(t)
			reserveFixture(t, paths, ids, manifest, time.Now().UTC())
			moved := paths.Database + ".moved"
			if err := os.Rename(paths.Database, moved); err != nil {
				t.Fatal(err)
			}
			if empty {
				if err := os.WriteFile(paths.Database, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ReleaseClassificationReservation(ctx, paths, manifest); err == nil {
				t.Fatal("reported cleanup without the reserved archive")
			}
			if _, err := Classify(ctx, paths, ClassifyOptions{ReservationFile: manifest, LocalModel: "fixture"}); err == nil {
				t.Fatal("classified a replacement archive")
			}
			if _, err := ReserveClassification(ctx, paths, ReserveClassificationOptions{IDsFile: ids, Output: manifest + ".new", Duration: time.Hour}); err == nil {
				t.Fatal("reserved a missing archive")
			}
			info, err := os.Stat(paths.Database)
			if empty {
				if err != nil || info.Size() != 0 {
					t.Fatalf("mutated empty replacement: %v %v", info, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("created replacement archive: %v", err)
			}
			saved := paths
			saved.Database = moved
			if strings.Count(recoveryQueueStates(t, saved), "recovery_pending:") != 2 {
				t.Fatal("changed the moved reservation")
			}
		})
	}
}
