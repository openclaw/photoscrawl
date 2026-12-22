package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openclaw/photoscrawl/internal/photos"
)

const fixtureBearer = "fixture_only_abc123"
const fixtureModel = "tenant/Arbitrary:exact"
const remoteContent = `{"scene_summary":"Synthetic rectangle","visible_text_summary":null,"place_candidates":[],"landmark_candidates":[],"merchant_or_venue_candidates":[],"food_or_objects":["rectangle"],"people_presence":"none","privacy_sensitivity":[],"cluster_terms":["synthetic"],"uncertainties":[]}`

func remoteFixture(t *testing.T) Paths {
	t.Helper()
	requirePrivateManifestStorage(t)
	paths := testPaths(t)
	root := paths.DataDir
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	assets := []photos.Asset{{LocalIdentifier: "private-hidden", MediaType: "image", Hidden: true}}
	for _, id := range []string{"private-a", "private-b", "private-cloud"} {
		path := filepath.Join(root, id+".png")
		if id != "private-cloud" {
			writeSyntheticPNG(t, path, color.White)
		}
		assets = append(assets, photos.Asset{LocalIdentifier: id, MediaType: "image", Resources: []photos.Resource{{SourceIdentifier: id, Type: "photo", LocalPath: path, AvailableLocally: id != "private-cloud"}}})
	}
	provider := fakeProvider{snapshot: photos.LibrarySnapshot{Provider: "fake", AuthorizationStatus: "authorized", Assets: assets}}
	if _, err := Crawl(t.Context(), paths, CrawlOptions{LibraryPath: t.TempDir(), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYNTHETIC_MODEL_TOKEN", fixtureBearer)
	return paths
}

func remotePlan(t *testing.T, paths Paths, endpoint, ids string) ModelUploadOptions {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "ids")
	if err := os.WriteFile(file, []byte(ids), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := PlanModelUpload(t.Context(), paths, UploadPlanOptions{IDsFile: file, Output: filepath.Join(root, "plan.json"), Model: fixtureModel, Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	if result.Host == "" || !strings.HasPrefix(endpoint, "https://"+result.Host) || len(result.ManifestSHA256) != 64 {
		t.Fatal("missing plan binding")
	}
	return ModelUploadOptions{Manifest: result.Manifest, ManifestSHA256: result.ManifestSHA256, TokenEnv: "SYNTHETIC_MODEL_TOKEN", AllowModelUpload: true, Notice: &bytes.Buffer{}}
}

func trustedFixture(t *testing.T, server *httptest.Server) *http.Transport {
	t.Helper()
	transport := remoteTransport()
	if transport.Proxy != nil {
		t.Fatal("ambient proxies enabled")
	}
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

func remoteReply(content string) string {
	return fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","tool_calls":[],"content":%q}}]}`, content)
}

func TestRemoteModelUploadHTTPSAndIndependentEvidence(t *testing.T) {
	paths := remoteFixture(t)
	image, err := os.ReadFile(filepath.Join(paths.DataDir, "private-a.png"))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS == nil || r.Method != "POST" || r.URL.EscapedPath() != "/tenant%2Fwest/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
			t.Error("unexpected request transport or credentials")
		}
		data, err := io.ReadAll(r.Body)
		var req openAIChatCompletionRequest
		if err != nil || json.Unmarshal(data, &req) != nil || req.Model != fixtureModel || req.MaxTokens != 2048 || len(req.Messages) != 1 || len(req.Messages[0].Content) != 2 || req.Messages[0].Content[1].ImageURL == nil || req.Messages[0].Content[1].ImageURL.URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(image) || bytes.Contains(data, []byte("private-")) || bytes.Contains(data, []byte(fixtureBearer)) {
			t.Error("unexpected model, selection metadata or image")
		}
		io.WriteString(w, `{"model":"`+fixtureModel+`",`+remoteReply(remoteContent)[1:])
	})
	first := httptest.NewTLSServer(handler)
	defer first.Close()
	second := httptest.NewTLSServer(handler)
	defer second.Close()
	local := httptest.NewServer(http.HandlerFunc(openAIResponseHandler))
	defer local.Close()
	if _, err := Classify(t.Context(), paths, ClassifyOptions{All: true, LocalModel: fixtureModel, LocalModelURL: local.URL, LocalModelAPI: "openai"}); err != nil {
		t.Fatal(err)
	}
	db := identityFixtureDB(t, paths)
	queue := func() string {
		var states string
		if err := db.QueryRow(`select group_concat(id||state||reason||updated_at||claim_owner||input_fingerprint,',' order by id) from classification_queue`).Scan(&states); err != nil {
			t.Fatal(err)
		}
		return states
	}
	before := queue()
	for i, server := range []*httptest.Server{first, second, first} {
		opts := remotePlan(t, paths, server.URL+"/tenant%2Fwest/v1", "private-a\nprivate-hidden\nprivate-cloud")
		if i == 1 {
			opts.TokenEnv = ""
			opts.TokenFile = filepath.Join(paths.DataDir, "credential")
			if err := os.WriteFile(opts.TokenFile, []byte(fixtureBearer+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != int32(i) {
			t.Fatal("planning contacted server")
		}
		transport := trustedFixture(t, server)
		result, err := executeModelUpload(t.Context(), paths, opts, syntheticRoundTripper(func(r *http.Request) (*http.Response, error) {
			if !strings.Contains(opts.Notice.(*bytes.Buffer).String(), server.Listener.Addr().String()) {
				t.Error("request before host notice")
			}
			return transport.RoundTrip(r)
		}))
		if err != nil || result != (ModelUploadResult{Attempted: 1, Classified: 1, Skipped: 1, Unavailable: 1}) {
			t.Fatalf("upload %d = %+v %v", i, result, err)
		}
		encoded, err := json.Marshal(result)
		if err != nil || string(encoded) != `{"attempted":1,"classified":1,"skipped":1,"unavailable":1}` {
			t.Fatal("unexpected aggregate output")
		}
	}
	if calls.Load() != 3 || before != queue() {
		t.Fatal("extra request or local queue mutation")
	}
	checkCount := func(want int, query string) {
		t.Helper()
		var got int
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s got %d want %d: %v", query, got, want, err)
		}
	}
	checkCount(3, `select count(*) from model_run where source like 'remote_multimodal:%'
		and json_extract(metadata_json,'$.cloud_transmitted')=1 and json_extract(metadata_json,'$.outcome')='classified'`)
	checkCount(3, `select count(distinct source) from model_observation where observation_type='scene_summary'
		and asset_id=(select id from asset where local_identifier='private-a')`)
	checkCount(2, `select count(*) from evidence_ref where source like 'remote_multimodal:%'
		and json_extract(value_json,'$.reported_model_id')='tenant/Arbitrary:exact'
		and json_extract(value_json,'$.network_scope')='remote' and json_extract(value_json,'$.local_only')=0
		and length(json_extract(value_json,'$.image_sha256'))=64 and json_extract(value_json,'$.resource_id') is not null
		and json_extract(value_json,'$.raw_response') is not null`)
	checkCount(2, `select count(*) from observation_fts where title='Synthetic rectangle'`)
}

func TestRemoteModelUploadFailsClosed(t *testing.T) {
	paths := remoteFixture(t)
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	plain := httptest.NewServer(handler)
	defer plain.Close()
	transport := trustedFixture(t, server)
	opts := remotePlan(t, paths, server.URL, "private-a\nprivate-b\nprivate-cloud")
	if err := os.WriteFile(filepath.Join(paths.DataDir, "unsafe"), []byte(fixtureBearer), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(paths.DataDir, "unsafe"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EMPTY_FIXTURE", "")
	t.Setenv("BAD_FIXTURE", fixtureBearer+"\ninvalid")
	for name, change := range map[string]func(*ModelUploadOptions){
		"no consent":              func(o *ModelUploadOptions) { o.AllowModelUpload = false },
		"no credential":           func(o *ModelUploadOptions) { o.TokenEnv = "" },
		"missing value":           func(o *ModelUploadOptions) { o.TokenEnv = "EMPTY_FIXTURE" },
		"invalid value":           func(o *ModelUploadOptions) { o.TokenEnv = "BAD_FIXTURE" },
		"conflicting credentials": func(o *ModelUploadOptions) { o.TokenFile = "also" },
		"public credential":       func(o *ModelUploadOptions) { o.TokenEnv = ""; o.TokenFile = filepath.Join(paths.DataDir, "unsafe") },
		"wrong digest":            func(o *ModelUploadOptions) { o.ManifestSHA256 = strings.Repeat("0", 64) },
		"no notice":               func(o *ModelUploadOptions) { o.Notice = nil },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := opts
			change(&candidate)
			_, err := executeModelUpload(t.Context(), paths, candidate, transport)
			if err == nil || strings.Contains(err.Error(), fixtureBearer) {
				t.Fatal("expected safe rejection")
			}
		})
	}
	data, err := os.ReadFile(opts.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*UploadPlan){
		"plain HTTP": func(p *UploadPlan) { p.Endpoint = plain.URL + "/v1/chat/completions" },
		"credentials": func(p *UploadPlan) {
			p.Endpoint = "https://" + fixtureBearer + "@" + server.Listener.Addr().String() + "/v1/chat/completions"
		},
		"query": func(p *UploadPlan) { p.Endpoint += "?token=" + fixtureBearer },
		"expired": func(p *UploadPlan) {
			p.CreatedAt = p.CreatedAt.Add(-2 * time.Hour)
			p.ExpiresAt = p.ExpiresAt.Add(-2 * time.Hour)
		},
		"future": func(p *UploadPlan) {
			p.CreatedAt = p.CreatedAt.Add(time.Hour)
			p.ExpiresAt = p.ExpiresAt.Add(time.Hour)
		},
		"version one":   func(p *UploadPlan) { p.Version = 1 },
		"upload size":   func(p *UploadPlan) { p.Assets[1].UploadBytes++ },
		"upload digest": func(p *UploadPlan) { p.Assets[1].UploadSHA256 = "changed" },
		"wrong archive": func(p *UploadPlan) { p.Database += ".other" },
		"executable":    func(p *UploadPlan) { p.Executable = true },
		"duplicate":     func(p *UploadPlan) { p.Assets = append(p.Assets, p.Assets[0]) },
		"fingerprint":   func(p *UploadPlan) { p.Assets[1].InputFingerprint = "changed" },
		"source":        func(p *UploadPlan) { p.Assets[1].SourceLibraryID = "changed" },
		"kind":          func(p *UploadPlan) { p.Assets[1].ResourceKind = "changed" },
		"size":          func(p *UploadPlan) { p.Assets[1].ImageBytes++ },
		"hash":          func(p *UploadPlan) { p.Assets[1].ImageSHA256 = "changed" },
	} {
		t.Run(name, func(t *testing.T) {
			var plan UploadPlan
			if err := json.Unmarshal(data, &plan); err != nil {
				t.Fatal(err)
			}
			change(&plan)
			body, err := json.MarshalIndent(plan, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			body = append(body, '\n')
			if err := os.WriteFile(opts.Manifest, body, 0600); err != nil {
				t.Fatal(err)
			}
			candidate := opts
			sum := sha256.Sum256(body)
			candidate.ManifestSHA256 = hex.EncodeToString(sum[:])
			_, err = executeModelUpload(t.Context(), paths, candidate, transport)
			if err == nil || strings.Contains(err.Error(), fixtureBearer) {
				t.Fatal("expected safe rejection")
			}
		})
	}
	if err := os.WriteFile(opts.Manifest, data, 0600); err != nil {
		t.Fatal(err)
	}
	writeSyntheticPNG(t, filepath.Join(paths.DataDir, "private-cloud.png"), color.White)
	if _, err := executeModelUpload(t.Context(), paths, opts, transport); err == nil {
		t.Fatal("promoted unavailable asset")
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected requests: %d", calls.Load())
	}
}

func TestRemoteModelUploadFailurePrivacy(t *testing.T) {
	paths := remoteFixture(t)
	var calls, redirects atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects.Add(1) }))
	defer other.Close()
	const prose = "discard-provider-prose"
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"wrong token", 401, prose + fixtureBearer},
		{"redirect", 307, prose + fixtureBearer},
		{"invalid json", 200, prose + fixtureBearer},
		{"oversized", 200, remoteReply(remoteContent) + strings.Repeat(" ", remoteResponseLimit)},
		{"provider error", 200, `{"error":"` + fixtureBearer + `",` + remoteReply(remoteContent)[1:]},
		{"different model", 200, `{"model":"` + fixtureBearer + `",` + remoteReply(remoteContent)[1:]},
		{"description instruction", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", `Describe only visible\nevidence in this user-owned photo.`, 1))},
		{"field instruction", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", "One useful sentence.", 1))},
		{"tool request", 200, strings.Replace(remoteReply(remoteContent), `"tool_calls":[]`, `"tool_calls":[{}]`, 1)},
		{"invalid tools", 200, strings.Replace(remoteReply(remoteContent), `"tool_calls":[]`, `"tool_calls":{}`, 1)},
		{"truncated", 200, strings.Replace(remoteReply(remoteContent), "stop", "length", 1)},
		{"refusal", 200, strings.Replace(remoteReply(remoteContent), `"role"`, `"refusal":"`+fixtureBearer+`","role"`, 1)},
		{"prompt leakage", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", "Do not use markdown fences", 1))},
		{"malformed content", 200, remoteReply(prose + remoteContent)},
		{"duplicate", 200, remoteReply(`{"scene_summary":"` + prose + `",` + remoteContent[1:])},
		{"unexpected field", 200, remoteReply(`{"extra":"` + prose + `",` + remoteContent[1:])},
		{"wrong type", 200, remoteReply(strings.Replace(remoteContent, "[]", "[false]", 1))},
		{"search term echo", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", "Fixture only abc123", 1))},
		{"token echo", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", fixtureBearer, 1))},
		{"escaped echo", 200, remoteReply(strings.Replace(remoteContent, "Synthetic rectangle", `\u0066`+fixtureBearer[1:], 1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.Copy(io.Discard, r.Body)
				if r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
					t.Error("missing fixture authorization")
				}
				if tc.status == 307 {
					w.Header().Set("Location", other.URL+"/?"+fixtureBearer)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			opts := remotePlan(t, paths, server.URL, "private-a\nprivate-b")
			result, err := executeModelUpload(t.Context(), paths, opts, trustedFixture(t, server))
			if err == nil || result.Attempted != 1 || result.Classified != 0 || calls.Load() != before+1 || redirects.Load() != 0 {
				t.Fatalf("unexpected failure behavior: %+v, %v", result, err)
			}
			if tc.status != 200 && !strings.Contains(err.Error(), fmt.Sprint(tc.status)) {
				t.Fatal("missing safe HTTP status")
			}
			output := err.Error() + opts.Notice.(*bytes.Buffer).String()
			if strings.Contains(output, fixtureBearer) || strings.Contains(output, prose) || strings.Contains(output, "private-a") {
				t.Fatal("unsafe error output")
			}
		})
	}
	opts := remotePlan(t, paths, other.URL, "private-a")
	if _, err := ExecuteModelUpload(t.Context(), paths, opts); err == nil || redirects.Load() != 0 {
		t.Fatal("accepted untrusted TLS")
	}
	_, err := executeModelUpload(t.Context(), paths, opts, syntheticRoundTripper(func(req *http.Request) (*http.Response, error) {
		httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return nil, errors.New(prose + fixtureBearer)
	}))
	if err == nil || strings.Contains(err.Error(), fixtureBearer) || strings.Contains(err.Error(), prose) {
		t.Fatal("unsafe transport error")
	}
	db := identityFixtureDB(t, paths)
	var failures, evidence, observations int
	if err := db.QueryRow(`select count(*) from model_run where json_extract(metadata_json,'$.cloud_transmitted') is null
		and json_extract(metadata_json,'$.transmitted_image_bytes') is null
		and length(json_extract(metadata_json,'$.image_sha256'))=64
		and json_extract(metadata_json,'$.outcome') in ('http_error','invalid_completion','transport_failed')`).Scan(&failures); err != nil || failures != int(calls.Load())+2 {
		t.Fatalf("failed transmission provenance %d %v", failures, err)
	}
	var reported int
	if err := db.QueryRow(`select count(*) from model_run where json_extract(metadata_json,'$.request_write')='reported_complete'`).Scan(&reported); err != nil || reported != int(calls.Load())+1 {
		t.Fatalf("lost write reports on rejected replies or transport failure: %d %v", reported, err)
	}
	if err := db.QueryRow(`select (select count(*) from evidence_ref where source like 'remote_multimodal:%'),(select count(*) from model_observation)`).Scan(&evidence, &observations); err != nil || evidence != 0 || observations != 0 {
		t.Fatal("persisted unsuccessful response")
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(paths.Database + suffix)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(prose)) || bytes.Contains(data, []byte(fixtureBearer)) || bytes.Contains(data, []byte("Synthetic rectangle")) {
			t.Fatal("unsafe archive contents")
		}
	}
}

func TestRemoteModelUploadRechecksBytesForEachRequest(t *testing.T) {
	for _, changed := range []string{"private-a", "private-b"} {
		t.Run(changed, func(t *testing.T) {
			paths := remoteFixture(t)
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.Copy(io.Discard, r.Body)
				if err := os.Remove(filepath.Join(paths.DataDir, changed+".png")); err != nil {
					t.Error(err)
				}
				io.WriteString(w, remoteReply(remoteContent))
			}))
			defer server.Close()
			opts := remotePlan(t, paths, server.URL, "private-a\nprivate-b")
			result, err := executeModelUpload(t.Context(), paths, opts, trustedFixture(t, server))
			if err == nil || calls.Load() != 1 || result.Attempted != 1 || (changed == "private-b" && result.Classified != 1) {
				t.Fatal("changed file did not stop execution")
			}
			db := identityFixtureDB(t, paths)
			var outcome string
			var observations int
			if err := db.QueryRow(`select json_extract(metadata_json,'$.outcome'),(select count(*) from model_observation) from model_run where json_extract(metadata_json,'$.cloud_transmitted')=1`).Scan(&outcome, &observations); err != nil {
				t.Fatal(err)
			}
			if changed == "private-a" && (outcome != "input_changed" || observations != 0) {
				t.Fatal("stale classification saved or missing transmission record")
			}
			if changed == "private-b" && (outcome != "classified" || observations == 0) {
				t.Fatal("lost successful first classification")
			}
		})
	}
}

func TestRemoteModelUploadRejectsReplacedArchive(t *testing.T) {
	paths := remoteFixture(t)
	opts := remotePlan(t, paths, "https://unused.invalid", "private-a")
	data, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(paths.Database, paths.Database+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Database, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = executeModelUpload(t.Context(), paths, opts, syntheticRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("attempted upload using a replacement archive")
		return nil, nil
	}))
	if err == nil || !strings.Contains(err.Error(), "original local archive") {
		t.Fatal("replacement was not rejected")
	}
}

func TestRemoteModelUploadNeedsPendingRunToSaveObservations(t *testing.T) {
	paths := remoteFixture(t)
	db := identityFixtureDB(t, paths)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if _, err := db.Exec(`delete from model_run where completed_at=''`); err != nil {
			t.Error(err)
		}
		io.WriteString(w, remoteReply(remoteContent))
	}))
	defer server.Close()
	opts := remotePlan(t, paths, server.URL, "private-a")
	result, err := executeModelUpload(t.Context(), paths, opts, trustedFixture(t, server))
	if err == nil || result.Attempted != 1 || result.Classified != 0 {
		t.Fatal("classified without pending record")
	}
	var observations int
	if err := db.QueryRow(`select count(*) from model_observation`).Scan(&observations); err != nil || observations != 0 {
		t.Fatal("orphaned observations")
	}
}
