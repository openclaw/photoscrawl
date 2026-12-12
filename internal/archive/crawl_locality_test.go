package archive

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openclaw/photoscrawl/internal/photos"
)

func TestCrawlLocalityPreservesClassification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	crawl := func(at string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	crawl("2026-12-11T10:00:00Z")
	if _, err := Classify(ctx, paths, ClassifyOptions{All: true, Now: fixedClock("2026-12-11T10:01:00Z")}); err != nil {
		t.Fatal(err)
	}
	snapshot.Assets[0].Resources[0].AvailableLocally = true
	snapshot.Assets[0].Resources[0].NeedsDownload = false
	snapshot.Assets[0].Resources[0].Availability = "local"
	snapshot.Assets[0].Resources[0].LocalPath = "/synthetic/original.heic"
	snapshot.Assets[0].Resources[0].FileSize = 1234
	snapshot.Assets[0].Resources[0].Metadata = map[string]any{"local_availability_raw": 1, "local_path_source": "photos_library_package", "file_size_source": "provider"}
	snapshot.Assets[0].Resources = append(snapshot.Assets[0].Resources, photos.Resource{SourceIdentifier: "photos_library_package:preview", Type: "thumbnail", LocalPath: "/synthetic/preview.jpg", AvailableLocally: true})
	result := crawl("2026-12-11T10:02:00Z")
	if result.AssetsChanged != 1 || result.QueuedForClassify != 0 {
		t.Fatalf("locality change: changed=%d queued=%d", result.AssetsChanged, result.QueuedForClassify)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var localPath string
	if err := db.DB().QueryRowContext(ctx, `select local_path from asset_resource where source_identifier = 'fixture-photo'`).Scan(&localPath); err != nil {
		t.Fatal(err)
	}
	if localPath != "/synthetic/original.heic" {
		t.Fatalf("stale resource path %q", localPath)
	}
	if _, err := db.DB().ExecContext(ctx, `update classification_queue set state='reserved_done', claim_owner='synthetic-owner', claim_expires_at='2026-12-11T11:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	snapshot.Assets[0].Resources[0].LocalPath = ""
	snapshot.Assets[0].Resources[0].AvailableLocally = false
	if result := crawl("2026-12-11T10:03:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("offload queued %d", result.QueuedForClassify)
	}
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var state, owner string
	if err := db.DB().QueryRowContext(ctx, `select state, claim_owner from classification_queue`).Scan(&state, &owner); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if state != "reserved_done" || owner != "synthetic-owner" {
		t.Fatalf("reservation changed: %s %s", state, owner)
	}
	snapshot.Assets[0].Metadata = map[string]any{"caption": "A real metadata change"}
	if result := crawl("2026-12-11T10:04:00Z"); result.QueuedForClassify != 1 {
		t.Fatalf("metadata change queued %d", result.QueuedForClassify)
	}
	snapshot.Assets[0].Resources[0].FileSize = 4321
	if result := crawl("2026-12-11T10:05:00Z"); result.QueuedForClassify != 1 {
		t.Fatalf("known resource size change queued %d", result.QueuedForClassify)
	}
}

func TestCrawlRequeuesPreviouslyUnavailableLocalImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	snapshot.Assets[0].Resources[0].NeedsDownload = false
	crawl := func(at string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	crawl("2026-12-11T10:00:00Z")
	server := httptest.NewServer(http.HandlerFunc(openAIResponseHandler))
	defer server.Close()
	classify := func(at string) ClassifyResult {
		t.Helper()
		result, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "synthetic", LocalModelAPI: "openai", LocalModelURL: server.URL, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := classify("2026-12-11T10:01:00Z"); result.ContentClassified != 0 {
		t.Fatalf("unexpected content: %#v", result)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `update classification_queue set claim_owner='active', claim_expires_at='2026-12-11T11:00:00Z' where state='content_unavailable'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	snapshot.Assets[0].Resources = append(snapshot.Assets[0].Resources, photos.Resource{SourceIdentifier: "photos_library_package:preview", Type: "thumbnail", LocalPath: writeModelTestImage(t), AvailableLocally: true})
	if result := crawl("2026-12-11T10:02:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("active claim requeued %d", result.QueuedForClassify)
	}
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := db.DB().QueryRowContext(ctx, `select claim_owner from classification_queue`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "active" {
		t.Fatalf("active owner changed: %q", owner)
	}
	if _, err := db.DB().ExecContext(ctx, `update classification_queue set claim_owner='', claim_expires_at=null`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if result := crawl("2026-12-11T10:02:30Z"); result.QueuedForClassify != 1 {
		t.Fatalf("new local image queued %d", result.QueuedForClassify)
	}
	if result := classify("2026-12-11T10:03:00Z"); result.ContentClassified != 1 {
		t.Fatalf("new local image not classified: %#v", result)
	}
}

func TestCrawlRemembersProviderSizeAcrossLocalityChanges(t *testing.T) {
	for _, intermediate := range []string{"unknown", "package"} {
		t.Run(intermediate, func(t *testing.T) {
			ctx := context.Background()
			paths := testPaths(t)
			library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
			if err := mkdirLibrary(library); err != nil {
				t.Fatal(err)
			}
			snapshot := fakeSnapshot(false, false)
			resource := &snapshot.Assets[0].Resources[0]
			resource.FileSize = 1234
			crawl := func(at string) CrawlResult {
				t.Helper()
				result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			crawl("2026-12-11T10:00:00Z")
			resource.FileSize = 0
			if intermediate == "package" {
				resource.FileSize = 42
				resource.Metadata = map[string]any{"file_size_source": "photos_library_package", "local_path_source": "photos_library_package"}
			}
			if result := crawl("2026-12-11T10:01:00Z"); result.QueuedForClassify != 0 {
				t.Fatalf("locality change queued %d", result.QueuedForClassify)
			}
			resource.FileSize = 4321
			resource.Metadata = nil
			if result := crawl("2026-12-11T10:02:00Z"); result.QueuedForClassify != 1 {
				t.Fatalf("provider size change queued %d", result.QueuedForClassify)
			}
		})
	}
}

func TestCrawlEstablishesExistingArchiveBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	crawl := func(at string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	crawl("2026-12-11T10:00:00Z")
	removeBaseline := func() {
		t.Helper()
		db, err := openArchiveStore(ctx, paths.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.DB().ExecContext(ctx, `delete from sync_state where entity_type = 'classification_input_v1'`); err != nil {
			t.Fatal(err)
		}
	}
	removeBaseline()
	if result := crawl("2026-12-11T10:01:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("unchanged legacy asset queued %d", result.QueuedForClassify)
	}
	removeBaseline()
	snapshot.Assets[0].Albums[0].AlbumTitle = "Changed without a modification date"
	if result := crawl("2026-12-11T10:02:00Z"); result.QueuedForClassify != 1 {
		t.Fatalf("legacy album change queued %d", result.QueuedForClassify)
	}
	if result := crawl("2026-12-11T10:03:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("established baseline queued %d", result.QueuedForClassify)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	version, err := db.SchemaVersion(ctx)
	if err != nil || version != 6 {
		t.Fatalf("schema=%d err=%v", version, err)
	}
}

func TestCrawlExistingArchiveRecordsSizeProvenanceWithoutRequeue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	resource := &snapshot.Assets[0].Resources[0]
	resource.FileSize = 1234
	resource.LocalPath = "/synthetic/original.heic"
	resource.Metadata = map[string]any{"local_path_source": "photos_library_package"}
	crawl := func(at string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	crawl("2026-12-11T10:00:00Z")
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `delete from sync_state where entity_type = 'classification_input_v1';
update classification_queue set state='reserved_done', claim_owner='synthetic-owner', claim_expires_at='2026-12-11T11:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	resource.Metadata["file_size_source"] = "photos_library_package"
	if result := crawl("2026-12-11T10:01:00Z"); result.AssetsChanged != 1 || result.QueuedForClassify != 0 {
		t.Fatalf("provenance refresh: changed=%d queued=%d", result.AssetsChanged, result.QueuedForClassify)
	}
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var state, owner, source string
	if err := db.DB().QueryRowContext(ctx, `select state, claim_owner from classification_queue`).Scan(&state, &owner); err != nil {
		t.Fatal(err)
	}
	if state != "reserved_done" || owner != "synthetic-owner" {
		t.Fatalf("reservation changed: %s %s", state, owner)
	}
	if err := db.DB().QueryRowContext(ctx, `select json_extract(value_json, '$.metadata.file_size_source') from evidence_ref where evidence_kind='asset_resource'`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source != "photos_library_package" {
		t.Fatalf("provenance not refreshed: %q", source)
	}
}

func TestClassificationFingerprintPreservesContentAndIgnoresOrder(t *testing.T) {
	t.Parallel()
	asset := fakeSnapshot(false, false).Assets[0]
	asset.Resources = append(asset.Resources, photos.Resource{SourceIdentifier: "another", Type: "video", StableHash: "hash"})
	asset.Albums = append(asset.Albums, photos.AlbumMembership{AlbumID: "another", AlbumTitle: "Another"})
	original, err := classificationFingerprint(asset)
	if err != nil {
		t.Fatal(err)
	}
	asset.Resources[0], asset.Resources[1] = asset.Resources[1], asset.Resources[0]
	asset.Albums[0], asset.Albums[1] = asset.Albums[1], asset.Albums[0]
	reordered, err := classificationFingerprint(asset)
	if err != nil || reordered != original {
		t.Fatalf("order changed fingerprint: %v", err)
	}
	asset.Resources[0].StableHash = "new content"
	changed, err := classificationFingerprint(asset)
	if err != nil || changed == original {
		t.Fatalf("resource content did not change fingerprint: %v", err)
	}
}

func TestCrawlLocalityRefreshesDownloadFlagWithoutResettingClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	snapshot.Assets[0].Resources = append(snapshot.Assets[0].Resources, photos.Resource{SourceIdentifier: "photos_library_package:preview", Type: "thumbnail", LocalPath: "/synthetic/preview.jpg", AvailableLocally: true})
	crawl := func(at string) CrawlResult {
		t.Helper()
		result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock(at)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	crawl("2026-12-11T10:00:00Z")
	if _, err := Classify(ctx, paths, ClassifyOptions{All: true, Now: fixedClock("2026-12-11T10:00:30Z")}); err != nil {
		t.Fatal(err)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `update classification_queue set state='content_classified', claim_owner='active', claim_expires_at='2026-12-11T11:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	snapshot.Assets[0].Resources = snapshot.Assets[0].Resources[:1]
	if result := crawl("2026-12-11T10:01:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("offload queued %d", result.QueuedForClassify)
	}
	assertSearchCount(t, ctx, paths, "local_content_available", 0)
	assertSearchCount(t, ctx, paths, "local_content_unavailable", 1)
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var download, local int
	var queueState, owner string
	if err := db.DB().QueryRowContext(ctx, `select needs_download,state,claim_owner from classification_queue`).Scan(&download, &queueState, &owner); err != nil {
		t.Fatal(err)
	}
	if download != 1 || queueState != "content_classified" || owner != "active" {
		t.Fatalf("download=%d state=%s owner=%s", download, queueState, owner)
	}
	if err := db.DB().QueryRowContext(ctx, `select count(*) from asset_resource where local_path <> '' or available_locally <> 0`).Scan(&local); err != nil {
		t.Fatal(err)
	}
	if local != 0 {
		t.Fatalf("retained %d stale local resources", local)
	}
	// Older importers retained removed package paths. Recreate that state with
	// a matching full fingerprint but no classification baseline.
	if _, err := db.DB().ExecContext(ctx, `delete from sync_state where entity_type='classification_input_v1';
update asset_resource set local_path='/synthetic/preview.jpg', available_locally=1 where source_identifier='photos_library_package:preview';
update classification_queue set needs_download=0`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if result := crawl("2026-12-11T10:02:00Z"); result.QueuedForClassify != 0 {
		t.Fatalf("legacy reconciliation queued %d", result.QueuedForClassify)
	}
	db, err = openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.DB().QueryRowContext(ctx, `select needs_download,state,claim_owner from classification_queue`).Scan(&download, &queueState, &owner); err != nil {
		t.Fatal(err)
	}
	if download != 1 || queueState != "content_classified" || owner != "active" {
		t.Fatalf("legacy download=%d state=%s owner=%s", download, queueState, owner)
	}
	if err := db.DB().QueryRowContext(ctx, `select count(*) from asset_resource where local_path <> '' or available_locally <> 0`).Scan(&local); err != nil {
		t.Fatal(err)
	}
	if local != 0 {
		t.Fatalf("retained %d legacy local resources", local)
	}
}

func TestCrawlRetriesOnlyDownloadFailuresWhenLocalImageAppears(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		queued       int
	}{
		{"download", "download PhotoKit preview: timed out after 2m0s", 1},
		{"model", "call local model: HTTP 503", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			paths := testPaths(t)
			library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
			if err := mkdirLibrary(library); err != nil {
				t.Fatal(err)
			}
			snapshot := fakeSnapshot(false, false)
			if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:00:00Z")}); err != nil {
				t.Fatal(err)
			}
			db, err := openArchiveStore(ctx, paths.Database)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB().ExecContext(ctx, `update classification_queue set state='content_failed',reason=?,updated_at='2026-12-11T10:00:00Z'`, tc.reason); err != nil {
				t.Fatal(err)
			}
			db.Close()
			snapshot.Assets[0].Resources = append(snapshot.Assets[0].Resources, photos.Resource{SourceIdentifier: "photos_library_package:preview", Type: "thumbnail", LocalPath: writeModelTestImage(t), AvailableLocally: true})
			result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:01:00Z")})
			if err != nil {
				t.Fatal(err)
			}
			if result.QueuedForClassify != tc.queued {
				t.Fatalf("queued %d want %d", result.QueuedForClassify, tc.queued)
			}
		})
	}
}

func TestLocalityRefreshDuringModelCallKeepsCurrentMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	snapshot.Assets[0].Resources[0].LocalPath = writeModelTestImage(t)
	snapshot.Assets[0].Resources[0].AvailableLocally = true
	snapshot.Assets[0].Resources[0].NeedsDownload = false
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		openAIResponseHandler(w, r)
	}))
	defer server.Close()
	finished := make(chan error, 1)
	go func() {
		_, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "synthetic", LocalModelAPI: "openai", LocalModelURL: server.URL, Now: fixedClock("2026-12-11T10:03:00Z")})
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		unblock()
		t.Fatal("model request did not start")
	}
	snapshot.Assets[0].Resources[0].LocalPath = ""
	snapshot.Assets[0].Resources[0].AvailableLocally = false
	snapshot.Assets[0].Resources[0].NeedsDownload = true
	_, crawlErr := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:02:00Z")})
	unblock()
	if crawlErr != nil {
		t.Fatal(crawlErr)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	assertSearchCount(t, ctx, paths, "local_content_available", 0)
	assertSearchCount(t, ctx, paths, "local_content_unavailable", 1)
}

func TestCrawlIgnoresPackageDerivedSizeChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	snapshot := fakeSnapshot(false, false)
	snapshot.Assets[0].Resources[0].FileSize = 1234
	snapshot.Assets[0].Resources[0].Metadata = map[string]any{"file_size_source": "photos_library_package", "local_path_source": "photos_library_package"}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	snapshot.Assets[0].Resources[0].FileSize = 567
	result, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-12-11T10:01:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if result.QueuedForClassify != 0 {
		t.Fatalf("package size change queued %d", result.QueuedForClassify)
	}
}
