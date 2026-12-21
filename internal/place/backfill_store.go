package place

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openclaw/crawlkit/store"
)

func ensureBackfillDirs(outDir string) error {
	for _, name := range []string{"outputs", "errors", "attempts", "logs"} {
		if err := os.MkdirAll(filepath.Join(outDir, name), 0o700); err != nil {
			return err
		}
	}
	return nil
}

func backfillJobs(outDir string, keys []backfillKey, attempt int) ([]backfillKey, error) {
	jobs := []backfillKey{}
	for _, key := range keys {
		if outputMatches(filepath.Join(outDir, "outputs", key.filename()+".json"), key) {
			continue
		}
		attempts, err := countAttempts(filepath.Join(outDir, "attempts", key.filename()+".jsonl"))
		if err != nil {
			return nil, err
		}
		if attempts == attempt-1 {
			jobs = append(jobs, key)
		}
	}
	return jobs, nil
}

func countAttempts(path string) (int, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	count := 0
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) != "" {
			count++
		}
	}
	return count, scanner.Err()
}

func countMatchingOutputs(outDir string, keys []backfillKey) int {
	count := 0
	for _, key := range keys {
		if outputMatches(filepath.Join(outDir, "outputs", key.filename()+".json"), key) {
			count++
		}
	}
	return count
}

func countFinalErrors(outDir string, keys []backfillKey) int {
	count := 0
	for _, key := range keys {
		if outputMatches(filepath.Join(outDir, "outputs", key.filename()+".json"), key) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(outDir, "errors", key.filename()+".json"))
		if err != nil {
			continue
		}
		var failure backfillError
		if json.Unmarshal(data, &failure) == nil && failure.Final && failure.Index == key.Index {
			count++
		}
	}
	return count
}

func loadBackfillKeys(ctx context.Context, dbPath string) ([]backfillKey, int, error) {
	filename, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, 0, err
	}
	db, err := store.OpenReadOnly(ctx, filename)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()

	// Older archives predate tombstones.
	var hasDeletedAt bool
	if err := db.DB().QueryRowContext(ctx, "select exists(select 1 from pragma_table_info('asset') where name = 'deleted_at')").Scan(&hasDeletedAt); err != nil {
		return nil, 0, err
	}
	assetFilter := ""
	if hasDeletedAt {
		assetFilter = "a.deleted_at is null and "
	}
	rows, err := db.DB().QueryContext(ctx, `
select a.id, a.creation_date, l.latitude, l.longitude, coalesce(l.horizontal_accuracy, 0)
from location_observation l
join asset a on a.id = l.asset_id
where `+assetFilter+`(l.latitude != 0 or l.longitude != 0)
order by l.latitude, l.longitude, coalesce(l.horizontal_accuracy, 0), a.creation_date, a.id
`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	byKey := map[string]*backfillKey{}
	locatedAssets := 0
	for rows.Next() {
		var assetID, takenAt string
		var lat, lon, accuracy float64
		if err := rows.Scan(&assetID, &takenAt, &lat, &lon, &accuracy); err != nil {
			return nil, 0, err
		}
		locatedAssets++
		key := coordinateKey(lat, lon, accuracy)
		existing := byKey[key]
		if existing == nil {
			byKey[key] = &backfillKey{
				Latitude:              lat,
				Longitude:             lon,
				AccuracyMeters:        accuracy,
				AssetCount:            1,
				RepresentativeAssetID: assetID,
				FirstSeen:             takenAt,
				LastSeen:              takenAt,
			}
			continue
		}
		existing.AssetCount++
		if takenAt < existing.FirstSeen || existing.FirstSeen == "" {
			existing.FirstSeen = takenAt
		}
		if takenAt > existing.LastSeen {
			existing.LastSeen = takenAt
			existing.RepresentativeAssetID = assetID
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	keys := make([]backfillKey, 0, len(byKey))
	for _, coordinate := range slices.Sorted(maps.Keys(byKey)) {
		key := byKey[coordinate]
		key.Index = len(keys)
		keys = append(keys, *key)
	}
	return keys, locatedAssets, nil
}

func coordinateKey(lat, lon, accuracy float64) string {
	return strconv.FormatFloat(lat, 'g', -1, 64) + "|" + strconv.FormatFloat(lon, 'g', -1, 64) + "|" + strconv.FormatFloat(accuracy, 'g', -1, 64)
}

func (key backfillKey) filename() string {
	return fmt.Sprintf("%06d", key.Index)
}

func outputMatches(path string, key backfillKey) bool {
	result, err := readBackfillOutput(path)
	if err != nil {
		return false
	}
	return result.Input.Location.Latitude == key.Latitude &&
		result.Input.Location.Longitude == key.Longitude &&
		result.Input.AccuracyMeters == key.AccuracyMeters
}

func readBackfillOutput(path string) (Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Result{}, err
	}
	var result Result
	if err := json.Unmarshal(data, &result); err != nil {
		return Result{}, err
	}
	if err := validateComplete(result); err != nil {
		return Result{}, err
	}
	return result, nil
}

func backfillRetryDelay(attempt int) time.Duration {
	switch attempt {
	case 2:
		return 2 * time.Minute
	case 3:
		return 10 * time.Minute
	default:
		return 30 * time.Minute
	}
}

func appendAttempt(path string, attempt backfillAttempt) error {
	data, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	return errors.Join(err, file.Close())
}

func appendProgress(path string, startedAt time.Time, result BackfillResult) error {
	elapsed := time.Since(startedAt).Seconds()
	rate := 0.0
	if elapsed > 0 {
		rate = float64(result.ProviderAttempts) / elapsed
	}
	line := fmt.Sprintf("%s\tattempts=%d\tok=%d\tattempt_failures=%d\tcooldowns=%d\trate=%.2f/s\n",
		time.Now().UTC().Format(time.RFC3339),
		result.ProviderAttempts,
		result.Successes,
		result.AttemptFailures,
		result.ProviderCooldowns,
		rate,
	)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.WriteString(line)
	return err
}

func writeJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".photoscrawl-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
