package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openclaw/crawlkit/store"
	"github.com/openclaw/photoscrawl/internal/photos"
)

func TestClassifyLocalModelWritesTypedObservations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(t.TempDir(), "fixture.jpeg")
	if err := os.WriteFile(imagePath, []byte("fixture image bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ollamaGenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if request.Model != "fixture-vision" || len(request.Images) != 1 {
			t.Errorf("request = %#v", request)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{
			Response: `{
				"scene_summary":"Outdoor street-food meal with satay skewers, prawns, sauces, and a shared table.",
				"visible_text_summary":"A small receipt-like slip is visible.",
				"place_candidates":["hawker centre"],
				"landmark_candidates":[],
				"merchant_or_venue_candidates":["satay stall candidate"],
				"food_or_objects":["satay skewers","grilled prawns","peanut sauce"],
				"people_presence":"hands only, no identity",
				"privacy_sensitivity":["receipt","hands"],
				"cluster_terms":["street_food","satay","shared_table"],
				"uncertainties":["exact venue is not proven"]
			}`,
			Done: true,
		})
	}))
	defer server.Close()

	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider:            "fake",
		PhotosVersion:       "fixture",
		AuthorizationStatus: "authorized",
		Assets: []photos.Asset{
			{
				LocalIdentifier: "fixture-local-model-asset",
				MediaType:       "image",
				MediaSubtypes:   "0",
				CreationDate:    "2026-05-27T12:00:00Z",
				Width:           100,
				Height:          80,
				Resources: []photos.Resource{
					{
						SourceIdentifier: "fixture-local-photo",
						Type:             "photo",
						UTI:              "public.jpeg",
						OriginalFilename: "fixture.jpeg",
						LocalPath:        imagePath,
						Availability:     "local",
						AvailableLocally: true,
					},
				},
			},
		},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{
		LibraryPath: libraryPath,
		Provider:    provider,
		Now:         fixedClock("2026-05-28T10:00:00Z"),
	}); err != nil {
		t.Fatal(err)
	}
	metadataOnly, err := Classify(ctx, paths, ClassifyOptions{
		All: true,
		Now: fixedClock("2026-05-28T10:05:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if metadataOnly.MetadataClassified != 1 || metadataOnly.ContentClassified != 0 {
		t.Fatalf("metadata classify result = %#v", metadataOnly)
	}

	started := fixedClock("2026-05-28T10:15:00Z")()
	now := started
	result, err := Classify(ctx, paths, ClassifyOptions{
		All:           true,
		LocalModel:    "fixture-vision",
		LocalModelURL: server.URL,
		Now: func() time.Time {
			tick := now
			now = now.Add(time.Second)
			return tick
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ContentClassified != 1 || result.ContentObservationsWritten == 0 || result.ContentClassificationFailures != 0 || result.WaitingForLocalContent != 0 {
		t.Fatalf("classify result = %#v", result)
	}
	if result.LocalModelAPI != localModelAPIOllama || result.LocalModelRequestedEndpoint != server.URL || len(result.LocalModelResponseEndpoints) != 1 || result.LocalModelResponseEndpoints[0] != server.URL || result.LocalModelNetworkScope != "loopback" || !result.TransmitsImageBytes || result.LocalModelHTTPRequestAttempts != 1 || result.LocalModelHTTPResponses != 1 {
		t.Fatalf("local model provenance = %#v", result)
	}

	search, err := Search(ctx, paths, SearchOptions{Query: "satay", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Results) == 0 || search.Results[0].ObservationID == "" {
		t.Fatalf("search = %#v", search.Results)
	}
	opened, err := Open(ctx, paths, search.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(opened.ModelObservations) == 0 || len(opened.ObservationTerms) == 0 {
		t.Fatalf("opened model observations=%d terms=%d", len(opened.ModelObservations), len(opened.ObservationTerms))
	}
	evidence, err := Evidence(ctx, paths, search.Results[0].ObservationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence.Evidence) == 0 {
		t.Fatal("expected local model evidence")
	}
	var foundProvenance bool
	for _, row := range evidence.Evidence {
		if row["source"] != localModelClassifierSource {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(row["value_json"].(string)), &value); err != nil {
			t.Fatal(err)
		}
		if value["endpoint"] == server.URL && value["network_scope"] == "loopback" && value["image_transmitted"] == true && value["transmitted_image_bytes"] == float64(len("fixture image bytes")) {
			foundProvenance = true
		}
	}
	if !foundProvenance {
		t.Fatalf("evidence provenance = %#v", evidence.Evidence)
	}
	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertObservationFTSWritersMapped(t, db.DB())
	var runMetadata, runStart, runEnd string
	if err := db.DB().QueryRowContext(ctx, `select metadata_json, started_at, completed_at from model_run where id = ?`, result.ModelRunID).Scan(&runMetadata, &runStart, &runEnd); err != nil {
		t.Fatal(err)
	}
	if runStart != started.Format(time.RFC3339Nano) || runEnd <= runStart {
		t.Fatalf("expected distinct model run times from %s, got %s to %s", started, runStart, runEnd)
	}
	if !strings.Contains(runMetadata, `"requested_endpoint":"`+server.URL+`"`) || !strings.Contains(runMetadata, `"response_endpoints":["`+server.URL+`"]`) || !strings.Contains(runMetadata, `"network_scope":"loopback"`) || !strings.Contains(runMetadata, `"http_request_attempts":1`) || !strings.Contains(runMetadata, `"http_responses_received":1`) {
		t.Fatalf("model run metadata = %s", runMetadata)
	}
}

func TestClassifyLocalModelRetriesContentFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	imagePath := writeModelTestImage(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake", PhotosVersion: "fixture", AuthorizationStatus: "authorized",
		Assets: []photos.Asset{{
			LocalIdentifier: "retry-local-model-asset", MediaType: "image", CreationDate: "2026-08-12T12:00:00Z",
			Resources: []photos.Resource{{SourceIdentifier: "retry-photo", Type: "photo", UTI: "public.jpeg", LocalPath: imagePath, AvailableLocally: true}},
		}},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-08-12T12:05:00Z")}); err != nil {
		t.Fatal(err)
	}
	failed, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", LocalModelAPI: localModelAPIOpenAI, LocalModelURL: server.URL, Now: fixedClock("2026-08-12T12:10:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if failed.ContentClassificationFailures != 1 {
		t.Fatalf("failed classify = %#v", failed)
	}

	server.Config.Handler = http.HandlerFunc(openAIResponseHandler)
	retried, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", LocalModelAPI: localModelAPIOpenAI, LocalModelURL: server.URL, Now: fixedClock("2026-08-19T12:15:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if retried.ContentClassified != 1 || retried.ContentClassificationFailures != 0 {
		t.Fatalf("retried classify = %#v", retried)
	}
}

func TestPromptLeakageCreatesQualityIssue(t *testing.T) {
	t.Parallel()
	observations := observationsFromPayload(map[string]any{
		"scene_summary":        "A retail display.",
		"visible_text_summary": "Return only valid compact JSON",
	})
	var found bool
	for _, observation := range observations {
		if observation.ObservationType == "quality_issue" && observation.ValueText == "model_prompt_leakage" {
			found = true
		}
	}
	if !found {
		t.Fatalf("observations = %#v", observations)
	}
}

func TestLocalModelOpenAIChatCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	imagePath := filepath.Join(t.TempDir(), "fixture.jpeg")
	if err := os.WriteFile(imagePath, []byte("fixture image bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		var request openAIChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if request.Model != "fixture-openai-vision" || len(request.Messages) != 1 || len(request.Messages[0].Content) != 2 {
			t.Errorf("request = %#v", request)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if request.Messages[0].Content[1].ImageURL == nil || !strings.HasPrefix(request.Messages[0].Content[1].ImageURL.URL, "data:") {
			t.Errorf("image part = %#v", request.Messages[0].Content[1])
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse{
			Choices: []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Content string `json:"content"`
				} `json:"message"`
			}{{
				Message: struct {
					Content string `json:"content"`
				}{Content: `{"scene_summary":"A plate of food.","food_or_objects":["plate"],"cluster_terms":["food"]}`},
			}},
		})
	}))
	defer server.Close()

	classifier, err := newLocalModelClassifier(ctx, "fixture-openai-vision", server.URL, localModelAPIOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	result, err := classifier.classify(ctx, imagePath)
	if err != nil {
		t.Fatal(err)
	}
	if result.Payload["scene_summary"] != "A plate of food." || len(result.Observations) == 0 || result.Endpoint != server.URL+"/v1/chat/completions" || result.HTTPRequests != 1 || result.HTTPResponses != 1 {
		t.Fatalf("result = %#v", result)
	}
}

func TestClassifyLocalModelRemoteContentRetryability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		mediaType       string
		resource        photos.Resource
		waiting         int
		secondProcessed int
	}{
		{
			name: "terminates non-image rows", mediaType: "video",
			resource: photos.Resource{SourceIdentifier: "fixture-remote-video", Type: "video", UTI: "com.apple.quicktime-movie", OriginalFilename: "fixture.mov"},
		},
		{
			name: "keeps images retryable", mediaType: "image",
			resource: photos.Resource{SourceIdentifier: "fixture-remote-photo", Type: "photo", UTI: "public.jpeg", OriginalFilename: "fixture.jpeg"},
			waiting:  1, secondProcessed: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			paths := testPaths(t)
			libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
			if err := mkdirLibrary(libraryPath); err != nil {
				t.Fatal(err)
			}
			tc.resource.Availability = "remote"
			tc.resource.NeedsDownload = true
			provider := fakeProvider{snapshot: photos.LibrarySnapshot{
				Provider: "fake", PhotosVersion: "fixture", AuthorizationStatus: "authorized",
				Assets: []photos.Asset{{
					LocalIdentifier: "fixture-remote-" + tc.mediaType + "-asset",
					MediaType:       tc.mediaType, MediaSubtypes: "0", CreationDate: "2026-05-27T12:00:00Z",
					Width: 100, Height: 80, Resources: []photos.Resource{tc.resource},
				}},
			}}
			if _, err := Crawl(ctx, paths, CrawlOptions{
				LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-05-28T10:00:00Z"),
			}); err != nil {
				t.Fatal(err)
			}
			first, err := Classify(ctx, paths, ClassifyOptions{
				All: true, LocalModel: "fixture-vision", Now: fixedClock("2026-05-28T10:15:00Z"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if first.Processed != 1 || first.WaitingForLocalContent != tc.waiting || first.ContentClassified != 0 || first.ContentClassificationFailures != 0 {
				t.Fatalf("first classify result = %#v", first)
			}
			second, err := Classify(ctx, paths, ClassifyOptions{
				All: true, LocalModel: "fixture-vision", Now: fixedClock("2026-05-28T10:20:00Z"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if second.Processed != tc.secondProcessed || (tc.waiting != 0 && second.WaitingForLocalContent != tc.waiting) {
				t.Fatalf("second classify result = %#v", second)
			}
		})
	}
}

func TestClassifyLocalModelRetriesUnavailableImagesOnlyWithDownloadsEnabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake",
		Assets: []photos.Asset{{
			LocalIdentifier: "fixture-unavailable-image",
			MediaType:       "image",
			CreationDate:    "2026-05-27T12:00:00Z",
			Resources: []photos.Resource{{
				SourceIdentifier: "shared-photo",
				Type:             "photo",
				OriginalFilename: "shared.jpeg",
				Availability:     "unknown",
			}},
		}},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-05-28T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	first, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", Now: fixedClock("2026-05-28T10:15:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if first.Processed != 1 || first.WaitingForLocalContent != 0 {
		t.Fatalf("first classify result = %#v", first)
	}
	second, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", Now: fixedClock("2026-05-28T10:20:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if second.Processed != 0 {
		t.Fatalf("unavailable image stayed retryable = %#v", second)
	}
	withDownloads, err := Classify(ctx, paths, ClassifyOptions{
		All:                  true,
		LocalModel:           "fixture-vision",
		AllowICloudDownloads: true,
		Now:                  fixedClock("2026-05-28T10:25:00Z"),
		previewExporter: func(context.Context, string, string, int, bool) error {
			return errors.New("fixture download failure")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if withDownloads.Processed != 1 || withDownloads.ICloudPreviewDownloadFailures != 1 {
		t.Fatalf("download-enabled retry = %#v", withDownloads)
	}
}

func TestClassifyLocalModelDownloadsTemporaryICloudPreview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{
			Response: `{"scene_summary":"Dinner at a shared table.","cluster_terms":["dinner","shared_table"]}`,
			Done:     true,
		})
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake",
		Assets: []photos.Asset{{
			LocalIdentifier: "fixture-cloud-shared-image",
			MediaType:       "image",
			CreationDate:    "2026-07-30T20:00:00Z",
			Width:           4032,
			Height:          3024,
			Resources: []photos.Resource{{
				SourceIdentifier: "cloud-shared-photo",
				Type:             "photo",
				OriginalFilename: "shared.jpeg",
				Availability:     "unknown",
			}},
		}},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-07-31T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}

	var exportedIdentifier, exportedPath string
	var exportedDimension int
	var exportedWithNetwork bool
	result, err := Classify(ctx, paths, ClassifyOptions{
		All:                  true,
		LocalModel:           "fixture-vision",
		LocalModelURL:        server.URL,
		AllowICloudDownloads: true,
		Now:                  fixedClock("2026-07-31T10:05:00Z"),
		previewExporter: func(_ context.Context, identifier, destination string, maxDimension int, allowNetwork bool) error {
			exportedIdentifier = identifier
			exportedPath = destination
			exportedDimension = maxDimension
			exportedWithNetwork = allowNetwork
			return os.WriteFile(destination, []byte("bounded preview bytes"), 0o600)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if exportedIdentifier != "fixture-cloud-shared-image" || exportedDimension != 1600 || !exportedWithNetwork {
		t.Fatalf("preview request = identifier %q dimension %d network %v", exportedIdentifier, exportedDimension, exportedWithNetwork)
	}
	if result.ContentClassified != 1 || result.ICloudPreviewsDownloaded != 1 || result.ICloudPreviewDownloadFailures != 0 {
		t.Fatalf("classify result = %#v", result)
	}
	if _, err := os.Stat(exportedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary preview was not removed: %v", err)
	}
	previewDir := filepath.Dir(exportedPath)
	if previewDir == paths.ClassificationPreviewCacheDir() {
		t.Fatalf("preview was written directly into the shared cache: %q", exportedPath)
	}
	if _, err := os.Stat(previewDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invocation preview directory was not removed: %v", err)
	}

	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var evidenceJSON string
	if err := db.DB().QueryRowContext(ctx, `
select value_json
from evidence_ref
where asset_id in (select id from asset where local_identifier = ?)
  and evidence_kind = 'content_classification'
`, "fixture-cloud-shared-image").Scan(&evidenceJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(evidenceJSON, `"image_path_class":"classification_preview"`) {
		t.Fatalf("preview evidence = %s", evidenceJSON)
	}
}

func TestClassifyLocalModelPrioritizesPendingRowsBeforeWaitingRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(t.TempDir(), "fixture.jpeg")
	if err := os.WriteFile(imagePath, []byte("fixture image bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{
			Response: `{"scene_summary":"A local image.","cluster_terms":["local_image"]}`,
			Done:     true,
		})
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider:            "fake",
		PhotosVersion:       "fixture",
		AuthorizationStatus: "authorized",
		Assets: []photos.Asset{
			{
				LocalIdentifier: "newer-remote-image",
				MediaType:       "image",
				MediaSubtypes:   "0",
				CreationDate:    "2026-05-28T12:00:00Z",
				Width:           100,
				Height:          80,
				Resources: []photos.Resource{
					{
						SourceIdentifier: "newer-remote-photo",
						Type:             "photo",
						UTI:              "public.jpeg",
						OriginalFilename: "remote.jpeg",
						Availability:     "remote",
						NeedsDownload:    true,
					},
				},
			},
			{
				LocalIdentifier: "older-local-image",
				MediaType:       "image",
				MediaSubtypes:   "0",
				CreationDate:    "2026-05-27T12:00:00Z",
				Width:           100,
				Height:          80,
				Resources: []photos.Resource{
					{
						SourceIdentifier: "older-local-photo",
						Type:             "photo",
						UTI:              "public.jpeg",
						OriginalFilename: "local.jpeg",
						LocalPath:        imagePath,
						Availability:     "local",
						AvailableLocally: true,
					},
				},
			},
		},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{
		LibraryPath: libraryPath,
		Provider:    provider,
		Now:         fixedClock("2026-05-28T10:00:00Z"),
	}); err != nil {
		t.Fatal(err)
	}
	first, err := Classify(ctx, paths, ClassifyOptions{
		Limit:         1,
		LocalModel:    "fixture-vision",
		LocalModelURL: server.URL,
		Now:           fixedClock("2026-05-28T10:15:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Processed != 1 || first.WaitingForLocalContent != 1 || first.ContentClassified != 0 {
		t.Fatalf("first classify result = %#v", first)
	}
	second, err := Classify(ctx, paths, ClassifyOptions{
		Limit:         1,
		LocalModel:    "fixture-vision",
		LocalModelURL: server.URL,
		Now:           fixedClock("2026-05-28T10:20:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Processed != 1 || second.ContentClassified != 1 || second.WaitingForLocalContent != 0 {
		t.Fatalf("second classify result = %#v", second)
	}
}

func TestPrepareClassificationPreviewGivesEachInvocationItsOwnFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	input := classifyInput{AssetID: "asset:one", LocalIdentifier: "ONE/L0/001"}
	exporter := func(_ context.Context, _, destination string, _ int, _ bool) error {
		return os.WriteFile(destination, []byte("preview"), 0o600)
	}
	first, err := prepareClassificationPreview(ctx, paths, &input, ClassifyOptions{previewExporter: exporter})
	if err != nil {
		t.Fatal(err)
	}
	second, err := prepareClassificationPreview(ctx, paths, &input, ClassifyOptions{previewExporter: exporter})
	if err != nil {
		t.Fatal(err)
	}
	if first == second || filepath.Dir(first) == filepath.Dir(second) {
		t.Fatalf("two invocations shared a preview path: %q and %q", first, second)
	}
	// Removing one invocation's directory must leave the other's file intact.
	if err := os.RemoveAll(filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("second invocation preview was disturbed: %v", err)
	}
	info, err := os.Stat(filepath.Dir(second))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("preview directory mode = %v, %v", info.Mode(), err)
	}
}

func TestClassifyCancelledPreviewLeavesQueueRowForRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{Response: `{"scene_summary":"retried cloud photo"}`, Done: true})
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake",
		Assets: []photos.Asset{{
			LocalIdentifier: "fixture-cloud-image",
			MediaType:       "image",
			CreationDate:    "2026-07-30T20:00:00Z",
			Width:           4032,
			Height:          3024,
			Resources: []photos.Resource{{
				SourceIdentifier: "cloud-photo",
				Type:             "photo",
				OriginalFilename: "cloud.jpeg",
				Availability:     "unknown",
			}},
		}},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-07-31T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	opts := ClassifyOptions{
		All:                  true,
		LocalModel:           "fixture-vision",
		LocalModelURL:        server.URL,
		AllowICloudDownloads: true,
		Now:                  fixedClock("2026-07-31T10:05:00Z"),
		previewExporter: func(context.Context, string, string, int, bool) error {
			// SIGINT cancels the run's context while the preview is in flight.
			cancelRun()
			return context.Canceled
		},
	}
	_, err := Classify(runCtx, paths, opts)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("classify error = %v, want context.Canceled", err)
	}
	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var state, reason string
	if err := db.DB().QueryRowContext(ctx, `select state, coalesce(reason, '') from classification_queue`).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || reason != "metadata_ingested" {
		t.Fatalf("cancelled preview changed queue state: state=%q reason=%q", state, reason)
	}

	opts.previewExporter = func(_ context.Context, _, destination string, _ int, _ bool) error {
		return os.WriteFile(destination, []byte("retried preview bytes"), 0o600)
	}
	retried, err := Classify(ctx, paths, opts)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Processed != 1 || retried.ContentClassified != 1 || retried.ContentObservationsWritten == 0 ||
		retried.ICloudPreviewsDownloaded != 1 || retried.ICloudPreviewDownloadFailures != 0 || retried.ContentClassificationFailures != 0 {
		t.Fatalf("retry after cancelled preview = %#v", retried)
	}
	if err := db.DB().QueryRowContext(ctx, `select state, reason from classification_queue`).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "content_classified" || reason != "local_model_observations" {
		t.Fatalf("retried queue state: state=%q reason=%q", state, reason)
	}
}

func TestClassifyStalledPreviewTimesOutWithoutAbortingRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{Response: `{"scene_summary":"unused"}`, Done: true})
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake",
		Assets: []photos.Asset{{
			LocalIdentifier: "fixture-stalled-cloud-image",
			MediaType:       "image",
			CreationDate:    "2026-07-30T20:00:00Z",
			Width:           4032,
			Height:          3024,
			Resources: []photos.Resource{{
				SourceIdentifier: "stalled-cloud-photo",
				Type:             "photo",
				OriginalFilename: "stalled.jpeg",
				Availability:     "unknown",
			}},
		}},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-07-31T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	result, err := Classify(ctx, paths, ClassifyOptions{
		All:                  true,
		LocalModel:           "fixture-vision",
		LocalModelURL:        server.URL,
		AllowICloudDownloads: true,
		PreviewTimeout:       20 * time.Millisecond,
		Now:                  fixedClock("2026-07-31T10:05:00Z"),
		previewExporter: func(ctx context.Context, _, _ string, _ int, _ bool) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("classify error = %v, want the run to finish", err)
	}
	if result.ICloudPreviewDownloadFailures != 1 {
		t.Fatalf("preview download failures = %d, want 1", result.ICloudPreviewDownloadFailures)
	}
	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var state, reason string
	if err := db.DB().QueryRowContext(ctx, `select state, coalesce(reason, '') from classification_queue`).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "content_failed" || !strings.Contains(reason, "timed out") {
		t.Fatalf("stalled preview queue row = state %q reason %q, want content_failed with a timeout reason", state, reason)
	}

	// A failed asset waits out a cooldown instead of being retried on every pass.
	exports := 0
	retry := func(at string) ClassifyResult {
		t.Helper()
		result, err := Classify(ctx, paths, ClassifyOptions{
			All:                  true,
			LocalModel:           "fixture-vision",
			LocalModelURL:        server.URL,
			AllowICloudDownloads: true,
			PreviewTimeout:       20 * time.Millisecond,
			Now:                  fixedClock(at),
			previewExporter: func(ctx context.Context, _, _ string, _ int, _ bool) error {
				exports++
				<-ctx.Done()
				return ctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := retry("2026-07-31T12:00:00Z"); result.Processed != 0 || exports != 0 {
		t.Fatalf("same-day retry processed %d assets with %d downloads, want the failed asset skipped", result.Processed, exports)
	}
	if result := retry("2026-08-08T10:05:00Z"); result.Processed != 1 || exports != 1 {
		t.Fatalf("retry after cooldown processed %d assets with %d downloads, want one retry", result.Processed, exports)
	}
}

func TestClassifyRequestTimeoutFailsAssetAndContinuesRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(ollamaGenerateResponse{Response: `{"scene_summary":"Dinner at a shared table.","cluster_terms":["dinner"]}`, Done: true})
	}))
	defer server.Close()
	cloudImage := func(identifier, created string) photos.Asset {
		return photos.Asset{
			LocalIdentifier: identifier,
			MediaType:       "image",
			CreationDate:    created,
			Width:           4032,
			Height:          3024,
			Resources: []photos.Resource{{
				SourceIdentifier: identifier + "-photo",
				Type:             "photo",
				OriginalFilename: identifier + ".jpeg",
				Availability:     "unknown",
			}},
		}
	}
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{
		Provider: "fake",
		Assets: []photos.Asset{
			cloudImage("fixture-timeout-image", "2026-07-30T21:00:00Z"),
			cloudImage("fixture-later-image", "2026-07-30T20:00:00Z"),
		},
	}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-07-31T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	result, err := Classify(ctx, paths, ClassifyOptions{
		All:                  true,
		LocalModel:           "fixture-vision",
		LocalModelURL:        server.URL,
		AllowICloudDownloads: true,
		Now:                  fixedClock("2026-07-31T10:05:00Z"),
		previewExporter: func(_ context.Context, identifier, destination string, _ int, _ bool) error {
			if identifier == "fixture-timeout-image" {
				// An http.Client timeout matches context.DeadlineExceeded while
				// the run's own context is still live.
				return fmt.Errorf("request timed out: %w", context.DeadlineExceeded)
			}
			return os.WriteFile(destination, []byte("bounded preview bytes"), 0o600)
		},
	})
	if err != nil {
		t.Fatalf("classify error = %v, want the run to continue past a request timeout", err)
	}
	if result.ContentClassified != 1 || result.ContentClassificationFailures != 1 {
		t.Fatalf("classify result = classified %d failures %d, want 1 and 1", result.ContentClassified, result.ContentClassificationFailures)
	}
	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	states := map[string]string{}
	rows, err := db.DB().QueryContext(ctx, `select a.local_identifier, q.state from classification_queue q join asset a on a.id = q.asset_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var identifier, state string
		if err := rows.Scan(&identifier, &state); err != nil {
			t.Fatal(err)
		}
		states[identifier] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if states["fixture-timeout-image"] != "content_failed" || states["fixture-later-image"] != "content_classified" {
		t.Fatalf("queue states = %v, want the timed-out asset failed and the later asset classified", states)
	}
}

func TestConcurrentClassifiersClaimEachAssetOnce(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var exports atomic.Int32
	exporter := func(_ context.Context, _ string, destination string, _ int, _ bool) error {
		if exports.Add(1) == 1 {
			close(started)
			<-release
		}
		return os.WriteFile(destination, []byte("fixture preview"), 0o600)
	}
	snapshot := photos.LibrarySnapshot{Provider: "fake", Assets: []photos.Asset{{
		LocalIdentifier: "claimed-asset", MediaType: "image", CreationDate: "2026-09-25T09:00:00Z",
		Resources: []photos.Resource{{SourceIdentifier: "claimed-photo", Type: "photo", UTI: "public.jpeg", NeedsDownload: true, Availability: "remote"}},
	}}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-09-25T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	type classifyOutcome struct {
		result ClassifyResult
		err    error
	}
	firstDone := make(chan classifyOutcome, 1)
	go func() {
		result, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", LocalModelURL: "http://127.0.0.1:1", AllowICloudDownloads: true, previewExporter: exporter, Now: fixedClock("2026-09-25T10:05:00Z")})
		firstDone <- classifyOutcome{result: result, err: err}
	}()
	select {
	case <-started:
	case first := <-firstDone:
		t.Fatalf("classifier exited before preview export: %v", first.err)
	}
	second, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", LocalModelURL: "http://127.0.0.1:1", AllowICloudDownloads: true, previewExporter: exporter, Now: fixedClock("2026-09-25T10:05:01Z")})
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	first := <-firstDone
	if first.err != nil {
		t.Fatal(first.err)
	}
	if exports.Load() != 1 || first.result.Processed+second.Processed != 1 || second.Processed != 0 {
		t.Fatalf("exports=%d first=%#v second=%#v", exports.Load(), first.result, second)
	}
}

func TestClassifyRejectsResultAfterRecrawlChangesInput(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var exports atomic.Int32
	exporter := func(_ context.Context, _ string, destination string, _ int, _ bool) error {
		if exports.Add(1) == 1 {
			close(started)
			<-release
		}
		return os.WriteFile(destination, []byte("fixture preview"), 0o600)
	}
	asset := photos.Asset{
		LocalIdentifier: "changing-asset", MediaType: "image", CreationDate: "2026-09-25T09:00:00Z", Width: 100, Height: 100,
		Resources: []photos.Resource{{SourceIdentifier: "changing-photo", Type: "photo", UTI: "public.jpeg", NeedsDownload: true, Availability: "remote"}},
	}
	snapshot := photos.LibrarySnapshot{Provider: "fake", Assets: []photos.Asset{asset}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-09-25T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	type classifyOutcome struct {
		result ClassifyResult
		err    error
	}
	firstDone := make(chan classifyOutcome, 1)
	go func() {
		result, err := Classify(ctx, paths, ClassifyOptions{All: true, LocalModel: "fixture-vision", LocalModelURL: "http://127.0.0.1:1", AllowICloudDownloads: true, previewExporter: exporter, Now: fixedClock("2026-09-25T10:05:00Z")})
		firstDone <- classifyOutcome{result: result, err: err}
	}()
	select {
	case <-started:
	case first := <-firstDone:
		t.Fatalf("classifier exited before preview export: %v", first.err)
	}
	asset.Width = 200
	snapshot.Assets[0] = asset
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-09-25T10:06:00Z")}); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	first := <-firstDone
	if first.err != nil {
		t.Fatal(first.err)
	}
	if first.result.Processed != 1 || exports.Load() != 2 {
		t.Fatalf("stale classify result = %#v", first.result)
	}
	db, err := store.OpenReadOnly(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	var state string
	if err := db.DB().QueryRowContext(ctx, `select state from classification_queue`).Scan(&state); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var metadataRows int
	if err := db.DB().QueryRowContext(ctx, `select count(*) from visual_observation where source = ?`, metadataClassifierSource).Scan(&metadataRows); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var evidenceJSON string
	if err := db.DB().QueryRowContext(ctx, `select value_json from evidence_ref where evidence_kind = 'classification_input'`).Scan(&evidenceJSON); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if state != "content_failed" || metadataRows == 0 || !strings.Contains(evidenceJSON, `"width":200`) {
		t.Fatalf("after stale result state=%q metadata rows=%d evidence=%s", state, metadataRows, evidenceJSON)
	}
}

func TestClassifyReclaimsExpiredLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Fixture Photos Library.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	snapshot := photos.LibrarySnapshot{Provider: "fake", Assets: []photos.Asset{{
		LocalIdentifier: "leased-asset", MediaType: "image", CreationDate: "2026-09-25T09:00:00Z",
	}}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: fakeProvider{snapshot: snapshot}, Now: fixedClock("2026-09-25T10:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `update classification_queue set claim_owner = 'abandoned', claim_expires_at = '2026-09-25T10:10:00Z'`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	active, err := Classify(ctx, paths, ClassifyOptions{All: true, Now: fixedClock("2026-09-25T10:05:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if active.Processed != 0 {
		t.Fatalf("active lease processed %d assets", active.Processed)
	}
	expired, err := Classify(ctx, paths, ClassifyOptions{All: true, Now: fixedClock("2026-09-25T10:11:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if expired.Processed != 1 || expired.MetadataClassified != 1 {
		t.Fatalf("expired lease classify = %#v", expired)
	}
}

func TestClassifyCompletionDiagnosticsPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	paths := testPaths(t)
	libraryPath := filepath.Join(t.TempDir(), "Synthetic.photoslibrary")
	if err := mkdirLibrary(libraryPath); err != nil {
		t.Fatal(err)
	}
	var complete atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request["max_tokens"] != float64(4096) {
			t.Errorf("budget = %v", request["max_tokens"])
		}
		content, finish := "private-synthetic-sentinel", "length"
		if complete.Load() {
			content = `{"scene_summary":"Synthetic plate."}`
			finish = "stop"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"content": content}}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 2048, "total_tokens": 2058, "completion_tokens_details": map[string]any{"reasoning_tokens": 2048}}})
	}))
	defer server.Close()
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "fake", PhotosVersion: "fixture", AuthorizationStatus: "authorized", Assets: []photos.Asset{{LocalIdentifier: "completion-diagnostics-fixture", MediaType: "image", CreationDate: "2026-08-12T12:00:00Z", Resources: []photos.Resource{{SourceIdentifier: "completion-fixture", Type: "photo", UTI: "public.jpeg", LocalPath: writeModelTestImage(t), AvailableLocally: true}}}}}}
	if _, err := Crawl(ctx, paths, CrawlOptions{LibraryPath: libraryPath, Provider: provider, Now: fixedClock("2026-08-12T12:05:00Z")}); err != nil {
		t.Fatal(err)
	}
	opts := ClassifyOptions{All: true, LocalModel: "fixture", LocalModelAPI: "openai", LocalModelURL: server.URL, LocalModelCompletion: CompletionConfig{MaxTokens: 4096}, Now: fixedClock("2026-08-12T12:10:00Z")}
	failed, err := Classify(ctx, paths, opts)
	if err != nil || failed.ContentClassificationFailures != 1 || len(failed.LocalModelDiagnostics) != 1 {
		t.Fatalf("result=%+v error=%v", failed, err)
	}
	db, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reason, metadata string
	if err := db.DB().QueryRowContext(ctx, `select reason from classification_queue`).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "truncated") || !strings.Contains(reason, "reasoning_tokens=2048") || strings.Contains(reason, "private-synthetic-sentinel") {
		t.Fatalf("queue reason = %s", reason)
	}
	if err := db.DB().QueryRowContext(ctx, `select metadata_json from model_run`).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metadata, `"finish_reason":"length"`) || !strings.Contains(metadata, `"reasoning_tokens":2048`) || strings.Contains(metadata, "private-synthetic-sentinel") {
		t.Fatalf("run metadata = %s", metadata)
	}
	complete.Store(true)
	opts.Now = fixedClock("2026-08-20T12:10:00Z")
	success, err := Classify(ctx, paths, opts)
	if err != nil || success.ContentClassified != 1 {
		t.Fatalf("result=%+v error=%v", success, err)
	}
	var evidence string
	if err := db.DB().QueryRowContext(ctx, `select value_json from evidence_ref where evidence_kind='content_classification'`).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(evidence, `"finish_reason":"stop"`) || !strings.Contains(evidence, `"max_tokens":4096`) {
		t.Fatalf("evidence = %s", evidence)
	}
}

func TestMetadataResourceLabelsKeepFirstOccurrencePerKind(t *testing.T) {
	input := classifyInput{Resources: []classifyResource{
		{ResourceType: " photo ", UTI: "public.jpeg"},
		{ResourceType: "photo", UTI: "public.jpeg"},
		{ResourceType: "alternate", UTI: "photo"},
	}}
	var labels []string
	for _, obs := range classifyFromMetadata(input) {
		if strings.HasPrefix(obs.ObservationType, "resource_") {
			labels = append(labels, obs.ObservationType+"="+obs.Label)
		}
	}
	if got := strings.Join(labels, ","); got != "resource_type=photo,resource_uti=public.jpeg,resource_type=alternate,resource_uti=photo" {
		t.Fatal(got)
	}
}
