package archive

import (
	"context"
	"encoding/json"
	"github.com/openclaw/photoscrawl/internal/photos"
	"image"
	"image/png"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUploadPlanSyntheticSelection(t *testing.T) {
	requirePrivateManifestStorage(t)
	ctx := context.Background()
	paths := testPaths(t)
	library := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(library); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(t.TempDir(), "synthetic.png")
	f, err := os.Create(photo)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	assets := []photos.Asset{
		{LocalIdentifier: "synthetic-local", MediaType: "image", Resources: []photos.Resource{{SourceIdentifier: "missing-preview", Type: "000-preview", LocalPath: filepath.Join(t.TempDir(), "missing.jpg"), AvailableLocally: true}, {SourceIdentifier: "local-resource", Type: "photo", UTI: "public.jpeg", LocalPath: photo, AvailableLocally: true}}},
		{LocalIdentifier: "synthetic-hidden", MediaType: "image", Hidden: true},
		{LocalIdentifier: "synthetic-cloud", MediaType: "image"},
	}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: library, Provider: fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "fake", AuthorizationStatus: "authorized", Assets: assets}}}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	ids := filepath.Join(root, "ids.json")
	if err := os.WriteFile(ids, []byte(`["synthetic-local","synthetic-hidden","synthetic-cloud"]`), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "plan.json")
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	opts := UploadPlanOptions{IDsFile: ids, Model: "fixture-model", Endpoint: "https://never-resolve.invalid/v1", Output: manifest, Now: func() time.Time { return now }}
	before, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	result, err := PlanModelUpload(ctx, paths, opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Upload != 1 || result.Skipped != 1 || result.Unavailable != 1 || !result.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("result=%+v", result)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var plan UploadPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Executable || plan.Endpoint != "https://never-resolve.invalid/v1/chat/completions" || len(plan.Assets) != 3 || len(plan.Assets[0].ImageSHA256) != 64 || plan.Assets[0].ImageBytes == 0 || plan.Assets[0].ResourceID == "" || plan.Assets[0].SourceLibraryID == "" || plan.Assets[0].InputFingerprint == "" {
		t.Fatalf("incomplete plan: %+v", plan)
	}
	info, _ := os.Stat(manifest)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	after, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("planning mutated archive")
	}
	if _, err := PlanModelUpload(ctx, paths, opts); err == nil {
		t.Fatal("overwrote manifest")
	}
	for _, selection := range []string{`[]`, `["unknown"]`, `["synthetic-local","synthetic-local"]`, `["synthetic-local","` + plan.Assets[0].AssetID + `"]`} {
		if err := os.WriteFile(ids, []byte(selection), 0600); err != nil {
			t.Fatal(err)
		}
		opts.Output = filepath.Join(root, "invalid.json")
		if _, err := PlanModelUpload(ctx, paths, opts); err == nil {
			t.Fatalf("accepted %s", selection)
		}
		if _, err := os.Stat(opts.Output); !os.IsNotExist(err) {
			t.Fatal("wrote invalid manifest")
		}
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := os.WriteFile(ids, []byte(`["synthetic-local"]`), 0600); err != nil {
		t.Fatal(err)
	}
	for i, query := range []string{"update classification_queue set input_fingerprint=''", "delete from classification_queue"} {
		if _, err := db.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
		opts.Output = filepath.Join(root, []string{"empty-fingerprint.json", "missing-queue.json"}[i])
		result, err := PlanModelUpload(ctx, paths, opts)
		if err != nil || result.Upload != 0 || result.Unavailable != 1 {
			t.Fatalf("unbound candidate: %+v %v", result, err)
		}
		data, err := os.ReadFile(opts.Output)
		if err != nil {
			t.Fatal(err)
		}
		var unbound UploadPlan
		if err := json.Unmarshal(data, &unbound); err != nil {
			t.Fatal(err)
		}
		if unbound.Assets[0].Reason != "missing_classification_fingerprint" {
			t.Fatal(unbound.Assets[0].Reason)
		}
	}

}

func requirePrivateManifestStorage(t *testing.T) {
	t.Helper()
	if err := verifyLocalPath(t.TempDir()); err != nil {
		t.Skipf("private manifest integration requires supported local storage: %v", err)
	}
}

func TestPlannedUploadEndpoint(t *testing.T) {
	for _, raw := range []string{"", "http://example.com", "https://secret@example.com", "https://example.com/?secret=fixture", "https://example.com/#fixture", "https://example.com/?"} {
		if _, err := plannedUploadEndpoint(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"https://example.com", "https://example.com/v1/", "https://example.com/v1/chat/completions"} {
		got, err := plannedUploadEndpoint(raw)
		if err != nil || got != "https://example.com/v1/chat/completions" {
			t.Fatalf("%s: %s, %v", raw, got, err)
		}
	}
}
func TestUploadPlanDoesNotEchoInvalidEndpoint(t *testing.T) {
	_, err := plannedUploadEndpoint("https://secret@example.com/?token=fixture-private")
	if err == nil || strings.Contains(err.Error(), "fixture-private") {
		t.Fatal(err)
	}
}

func TestUploadSelectionBoundsAndResourceFallback(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(root, "large.json")
	if err := os.WriteFile(large, make([]byte, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readUploadSelection(large); err == nil {
		t.Fatal("accepted oversized selection")
	}
	if _, err := readUploadSelection(root); err == nil {
		t.Fatal("accepted directory selection")
	}
	good := filepath.Join(root, "no-extension")
	if err := os.WriteFile(good, []byte("RIFF\x04\x00\x00\x00WEBPVP8 "), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("unsupported resource", func(t *testing.T) {
		requirePrivateManifestStorage(t)
		asset, _, err := inspectUploadResource(UploadPlanAsset{}, classifyResource{ID: "webp-resource", LocalPath: good})
		if err != nil || asset.Disposition != "unavailable" {
			t.Fatalf("webp=%+v %v", asset, err)
		}
	})
	endpoint, err := plannedUploadEndpoint("https://gateway.example/tenant%2Fwest/v1")
	if err != nil || endpoint != "https://gateway.example/tenant%2Fwest/v1/chat/completions" {
		t.Fatalf("escaped endpoint=%s %v", endpoint, err)
	}
}

func TestPlannedEndpointEncodedTrailingSlash(t *testing.T) {
	got, err := plannedUploadEndpoint("https://gateway.example/tenant%2F")
	if err != nil || got != "https://gateway.example/tenant%2F/chat/completions" {
		t.Fatalf("endpoint=%s %v", got, err)
	}
}

func TestPlannedEndpointProviderBase(t *testing.T) {
	got, err := plannedUploadEndpoint("https://gateway.example/v1beta/openai/")
	if err != nil || got != "https://gateway.example/v1beta/openai/chat/completions" {
		t.Fatalf("endpoint=%s %v", got, err)
	}
}

func TestManifestRejectsKnownSyncDestinations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	for _, relative := range []string{"Desktop", "Documents", "Library/Mobile Documents", "Library/CloudStorage/provider", "Dropbox", "OneDrive"} {
		directory := filepath.Join(root, relative)
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := verifyManifestDestination(filepath.Join(directory, "manifest.json")); err == nil {
			t.Fatalf("accepted sync destination %s", relative)
		}
	}
	private := filepath.Join(root, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifyManifestDestination(filepath.Join(private, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(private, "sync-alias")
	if err := os.Symlink(filepath.Join(root, "Dropbox"), alias); err != nil {
		t.Fatal(err)
	}
	if err := verifyManifestDestination(filepath.Join(alias, "manifest.json")); err == nil {
		t.Fatal("accepted symlink into sync root")
	}
}

func TestManifestChecksAccountHomeWithOverriddenHOME(t *testing.T) {
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	documents := filepath.Join(account.HomeDir, "Documents")
	if info, err := os.Stat(documents); err != nil || !info.IsDir() {
		t.Skip("account has no accessible Documents directory")
	}
	t.Setenv("HOME", t.TempDir())
	err = verifyManifestDestination(filepath.Join(documents, "synthetic-not-created.json"))
	if err == nil || !strings.Contains(err.Error(), "cloud-sync") {
		t.Fatalf("account home bypass: %v", err)
	}
}

func TestPrivateManifestKeepsValidatedParent(t *testing.T) {
	requirePrivateManifestStorage(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "private")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	file, publish, cleanup, err := createPrivateManifest(filepath.Join(parent, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	moved := filepath.Join(root, "moved")
	if err := os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("synthetic"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("published into replacement: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(moved, "manifest.json")); err != nil || string(data) != "synthetic" {
		t.Fatalf("lost held parent: %q %v", data, err)
	}
}

func TestPrivateManifestRejectsUnsafeAncestor(t *testing.T) {
	requirePrivateManifestStorage(t)
	ancestor := t.TempDir()
	if err := os.Chmod(ancestor, 0777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ancestor, 0700)
	parent := filepath.Join(ancestor, "private")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := createPrivateManifest(filepath.Join(parent, "manifest.json")); err == nil {
		t.Fatal("accepted replaceable ancestor")
	}
}
