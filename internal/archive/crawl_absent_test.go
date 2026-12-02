package archive

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openclaw/photoscrawl/internal/photos"
)

const (
	absentKept    = "0B1E5C9A-3D4F-4A6B-8C7D-9E0F1A2B3C4D/L0/001"
	absentGone    = "1C2F6DAB-4E50-4B7C-9D8E-AF102B3C4D5E/L0/001"
	absentOpaque  = "fixture-opaque-asset"
	absentLibrary = "Synthetic.photoslibrary"
)

// absenceProvider enumerates a fixed snapshot and answers the absence check
// from a fixed set, recording what it was asked.
type absenceProvider struct {
	snapshot photos.LibrarySnapshot
	gone     []string
	err      error
	asked    []string
}

func (p *absenceProvider) Snapshot(context.Context, string) (photos.LibrarySnapshot, error) {
	return p.snapshot, nil
}

func (p *absenceProvider) ConfirmAbsent(_ context.Context, identifiers []string) ([]string, error) {
	p.asked = append([]string(nil), identifiers...)
	if p.err != nil {
		return nil, p.err
	}
	var absent []string
	for _, identifier := range identifiers {
		if slices.Contains(p.gone, identifier) {
			absent = append(absent, identifier)
		}
	}
	return absent, nil
}

func absentSnapshot(provider string, identifiers ...string) photos.LibrarySnapshot {
	snapshot := photos.LibrarySnapshot{Provider: provider, AuthorizationStatus: "authorized"}
	for _, identifier := range identifiers {
		metadata := map[string]any{"photokit_local_identifier": identifier}
		if provider != "photokit" {
			identifier = strings.TrimSuffix(identifier, "/L0/001")
			metadata = map[string]any{"schema_source": "ZASSET"}
		}
		snapshot.Assets = append(snapshot.Assets, photos.Asset{
			LocalIdentifier: identifier, MediaType: "image", CreationDate: "2026-10-03T10:00:00Z", Metadata: metadata,
			Resources: []photos.Resource{{SourceIdentifier: "synthetic-original", Type: "photo", OriginalFilename: "absent-fixture.jpg"}},
		})
	}
	return snapshot
}

func TestCrawlTombstonesOnlyAssetsThePhotoKitProviderConfirmsAbsent(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), absentLibrary)
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	crawl := func(provider *absenceProvider, clock string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: provider, Now: fixedClock(clock)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	deletion := func(identifier string) (sql.NullString, sql.NullString) {
		t.Helper()
		db, err := openArchiveStore(ctx, paths.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var deletedAt, reason sql.NullString
		if err := db.DB().QueryRowContext(ctx, `select deleted_at, deletion_reason from asset where local_identifier = ?`, identifier).Scan(&deletedAt, &reason); err != nil {
			t.Fatal(err)
		}
		return deletedAt, reason
	}

	crawl(&absenceProvider{snapshot: absentSnapshot("photokit", absentKept, absentGone, absentOpaque)}, "2026-12-01T10:00:00Z")

	// A partial enumeration alone deletes nothing: the provider is asked about
	// the PhotoKit identifiers it left out, and opaque ones are never sent.
	partial := &absenceProvider{snapshot: absentSnapshot("photokit", absentKept)}
	result := crawl(partial, "2026-12-01T11:00:00Z")
	if !slices.Equal(partial.asked, []string{absentGone}) || result.AssetsDeleted != 0 || result.PreviouslySeenMissing != 2 {
		t.Fatalf("partial crawl asked %v, deleted %d, missing %d", partial.asked, result.AssetsDeleted, result.PreviouslySeenMissing)
	}
	if deletedAt, _ := deletion(absentGone); deletedAt.Valid {
		t.Fatal("unconfirmed missing asset was tombstoned")
	}

	// A failed check is reported and leaves the asset live.
	failing := &absenceProvider{snapshot: absentSnapshot("photokit", absentKept), err: errors.New("photos access is limited")}
	if result := crawl(failing, "2026-12-01T12:00:00Z"); result.AbsenceCheckError == "" || result.AssetsDeleted != 0 {
		t.Fatalf("failed check = %#v", result)
	}

	// A snapshot from another provider never asks the checker.
	fallback := &absenceProvider{snapshot: absentSnapshot("photos_sqlite_snapshot", absentKept), gone: []string{absentGone}}
	if result := crawl(fallback, "2026-12-01T12:30:00Z"); fallback.asked != nil || result.AssetsDeleted != 0 {
		t.Fatalf("fallback snapshot asked %v, deleted %d", fallback.asked, result.AssetsDeleted)
	}

	// A confirmed absence tombstones the asset, its resources, and its search row.
	confirmed := &absenceProvider{snapshot: absentSnapshot("photokit", absentKept), gone: []string{absentGone}}
	if result := crawl(confirmed, "2026-12-01T13:00:00Z"); result.AssetsDeleted != 1 {
		t.Fatalf("confirmed crawl deleted %d, want 1", result.AssetsDeleted)
	}
	if deletedAt, reason := deletion(absentGone); deletedAt.String != "2026-12-01T13:00:00Z" || reason.String != "absent_from_photos_library" {
		t.Fatalf("absent tombstone = %v %v", deletedAt, reason)
	}
	if deletedAt, _ := deletion(absentOpaque); deletedAt.Valid {
		t.Fatal("opaque identifier was tombstoned")
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var liveResources, searchRows int
	if err := db.DB().QueryRowContext(ctx, `
select count(*) from asset_resource r join asset a on a.id = r.asset_id
where a.local_identifier = ? and r.deleted_at is null`, absentGone).Scan(&liveResources); err != nil {
		t.Fatal(err)
	}
	if err := db.DB().QueryRowContext(ctx, `
select count(*) from asset_fts f join asset a on a.id = f.id where a.local_identifier = ?`, absentGone).Scan(&searchRows); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if liveResources != 0 || searchRows != 0 {
		t.Fatalf("absent asset kept %d live resources and %d search rows", liveResources, searchRows)
	}

	// The asset coming back restores it.
	back := &absenceProvider{snapshot: absentSnapshot("photokit", absentKept, absentGone)}
	if result := crawl(back, "2026-12-01T14:00:00Z"); result.AssetsRestored != 1 {
		t.Fatalf("returning asset restored %d, want 1", result.AssetsRestored)
	}
	if deletedAt, _ := deletion(absentGone); deletedAt.Valid {
		t.Fatal("returning asset stayed tombstoned")
	}
}
