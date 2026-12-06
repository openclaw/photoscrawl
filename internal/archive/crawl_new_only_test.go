package archive

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openclaw/photoscrawl/internal/photos"
)

func TestCrawlNewOnlyPreservesExistingStateAndDefersRefresh(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	initial := fakeSnapshot(false, true)
	initial.Assets = append(initial.Assets, photos.Asset{LocalIdentifier: "missing-history", MediaType: "image"}, photos.Asset{LocalIdentifier: "restore-later", MediaType: "image", DeletionReason: "synthetic deletion"})
	crawl := func(snapshot photos.LibrarySnapshot, newOnly bool, hour int) CrawlResult {
		t.Helper()
		got, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, NewOnly: newOnly, Now: fixedClock(fmt.Sprintf("2026-12-01T%02d:00:00Z", hour))})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	crawl(initial, false, 10)
	if _, err := Classify(ctx, paths, ClassifyOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	db := identityFixtureDB(t, paths)
	execTestSQL(t, db, `delete from crawl_seen_asset where asset_id in (select id from asset where local_identifier='missing-history')`)
	execTestSQL(t, db, `update classification_queue set claim_owner='synthetic-worker', claim_expires_at='2099-01-01T00:00:00Z'`)
	before := discoveryRows(t, db)
	beforeStatus, err := Status(ctx, paths)
	if err != nil {
		t.Fatal(err)
	}
	discovery := fakeSnapshot(true, true)
	discovery.Assets[1].DeletionReason = "delete-later"
	discovery.Assets = append(discovery.Assets,
		photos.Asset{LocalIdentifier: "missing-history", MediaType: "video"},
		photos.Asset{LocalIdentifier: "restore-later", MediaType: "image"},
		photos.Asset{LocalIdentifier: "new-photo", MediaType: "image", Resources: []photos.Resource{{SourceIdentifier: "original", Type: "photo"}}},
		photos.Asset{LocalIdentifier: "new-tombstone", MediaType: "image", DeletionReason: "synthetic deletion"})
	for hour := 11; hour <= 12; hour++ {
		got := crawl(discovery, true, hour)
		wantNew, wantSkipped := 2, 4
		if hour == 12 {
			wantNew, wantSkipped = 0, 6
		}
		if !got.NewOnly || got.AssetsNew != wantNew || got.AssetsSkipped != wantSkipped || got.AssetsChanged != 0 || got.AssetsRestored != 0 || got.PreviouslySeenMissing != 0 {
			t.Fatalf("discovery result: %#v", got)
		}
		if got.QueuedForClassify != wantNew/2 {
			t.Fatalf("discovery queued %d", got.QueuedForClassify)
		}
		// Compare every pre-existing row, including classified observations,
		// claimed queues, evidence, FTS, resources, and unchanged fingerprints.
		after := discoveryRows(t, db)
		for table, oldRows := range before {
			for _, old := range oldRows {
				found := false
				for _, current := range after[table] {
					if reflect.DeepEqual(old, current) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("discovery changed %s row: %#v", table, old)
				}
			}
		}
		var partial bool
		if err := db.QueryRow(`select json_extract(metadata_json, '$.new_only') from crawl_snapshot where id=?`, got.SnapshotID).Scan(&partial); err != nil || !partial {
			t.Fatalf("snapshot is not marked partial: %v", err)
		}
		status, err := Status(ctx, paths)
		if err != nil || status.LastImportAt != beforeStatus.LastImportAt {
			t.Fatalf("discovery advanced full-refresh time: %q, %v", status.LastImportAt, err)
		}
	}
	assertCount(t, db, "select count(*) from asset", 6)
	assertCount(t, db, "select count(*) from classification_queue q join asset a on a.id=q.asset_id where a.local_identifier='new-tombstone' and q.state='deleted'", 1)
	assertCount(t, db, "select count(*) from evidence_ref e join asset a on a.id=e.asset_id where a.local_identifier='new-tombstone' and e.evidence_kind='asset_tombstone'", 1)
	got := crawl(discovery, false, 13)
	if got.NewOnly || got.AssetsChanged < 2 || got.AssetsDeleted != 1 || got.AssetsRestored != 1 || got.QueuedForClassify < 2 {
		t.Fatalf("full refresh did not apply deferred changes: %#v", got)
	}
}

func discoveryRows(t *testing.T, db *sql.DB) map[string][]map[string]any {
	t.Helper()
	result := map[string][]map[string]any{}
	for _, table := range []string{"asset", "asset_resource", "album_membership", "location_observation", "evidence_ref", "classification_queue", "crawl_seen_asset", "source_library", "sync_state", "asset_fts", "text_observation", "visual_observation", "face_observation", "model_observation", "observation_fts", "observation_fts_rowid", "observation_term"} {
		var err error
		result[table], err = rows(context.Background(), db, "select * from "+table)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
	}
	return result
}

func TestCrawlNewOnlyPreservesProviderAliasAndSkipsAbsenceCheck(t *testing.T) {
	for _, first := range []string{"photokit", "photos_sqlite_snapshot"} {
		t.Run(first, func(t *testing.T) {
			paths := testPaths(t)
			library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
			if err := mkdirLibrary(library); err != nil {
				t.Fatal(err)
			}
			identifier, second, incoming := identityFixtureUUID, "photokit", identityFixtureUUID+"/L0/001"
			if first == "photokit" {
				identifier, second, incoming = incoming, "photos_sqlite_snapshot", identifier
			}
			if _, err := identityFixtureCrawl(t, paths, library, first, 0, identityFixtureAsset(first, identifier)); err != nil {
				t.Fatal(err)
			}
			db := identityFixtureDB(t, paths)
			before := discoveryRows(t, db)
			provider := &absenceProvider{snapshot: photos.LibrarySnapshot{Provider: second, Assets: []photos.Asset{identityFixtureAsset(second, incoming)}}}
			got, err := Crawl(context.Background(), paths, CrawlOptions{LibraryPath: library, Provider: provider, NewOnly: true, Now: fixedClock("2026-12-02T00:00:00Z")})
			if err != nil || got.AssetsSkipped != 1 || got.AssetsNew != 0 || !reflect.DeepEqual(discoveryRows(t, db), before) {
				t.Fatalf("alias discovery changed existing state: %#v, %v", got, err)
			}
			provider.snapshot.Assets = nil
			provider.gone = []string{incoming}
			if _, err := Crawl(context.Background(), paths, CrawlOptions{LibraryPath: library, Provider: provider, NewOnly: true, Now: fixedClock("2026-12-02T01:00:00Z")}); err != nil || provider.asked != nil || !reflect.DeepEqual(discoveryRows(t, db), before) {
				t.Fatalf("discovery inspected absent assets: %v, %v", provider.asked, err)
			}
		})
	}
}

func TestCrawlNewOnlyRollsBackAndDoesNotClaimFullFreshness(t *testing.T) {
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	opts := CrawlOptions{LibraryPath: library, NewOnly: true, Provider: fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "synthetic", Assets: []photos.Asset{{LocalIdentifier: "new", MediaType: "image"}}}}}
	if _, err := Crawl(context.Background(), paths, opts); err != nil {
		t.Fatal(err)
	}
	status, err := Status(context.Background(), paths)
	if err != nil || status.LastImportAt != "" {
		t.Fatalf("discovery-only archive reports full refresh: %#v, %v", status, err)
	}
	before := identityFixtureState(t, paths)
	opts.Provider = fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "synthetic", Assets: []photos.Asset{
		{LocalIdentifier: "new-second", MediaType: "image"},
		{LocalIdentifier: "invalid", DeletedAt: "2026-12-01T00:00:00Z"},
	}}}
	if _, err := Crawl(context.Background(), paths, opts); err == nil || !strings.Contains(err.Error(), "no deletion reason") {
		t.Fatalf("invalid discovery accepted: %v", err)
	}
	if after := identityFixtureState(t, paths); after != before {
		t.Fatal("failed discovery retained partial changes")
	}
}
