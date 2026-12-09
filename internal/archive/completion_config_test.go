package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompletionConfigEnvironmentAndOverrides(t *testing.T) {
	for _, name := range []string{"MAX_TOKENS", "REASONING_EFFORT", "REASONING_ENABLED", "REASONING_MAX_TOKENS"} {
		t.Setenv("PHOTOSCRAWL_LOCAL_MODEL_"+name, "")
	}
	c, err := ResolveCompletionConfig(nil)
	if err != nil || c.MaxTokens != 2048 {
		t.Fatalf("default = %+v, %v", c, err)
	}
	t.Setenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS", "4096")
	c, err = ResolveCompletionConfig(nil)
	if err != nil || c.MaxTokens != 4096 {
		t.Fatalf("env = %+v, %v", c, err)
	}
	for _, raw := range []string{"0", "-1", "oops", "999999999999999999999"} {
		t.Setenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS", raw)
		if _, err := ResolveCompletionConfig(nil); err == nil {
			t.Fatalf("accepted env %q", raw)
		}
		c, err = ResolveCompletionConfig(map[string]string{"local-model-max-tokens": "3072"})
		if err != nil || c.MaxTokens != 3072 {
			t.Fatalf("override = %+v, %v", c, err)
		}
	}
	for _, raw := range []string{"", "0", "-1", "oops"} {
		if _, err := ResolveCompletionConfig(map[string]string{"local-model-max-tokens": raw}); err == nil {
			t.Fatalf("accepted flag %q", raw)
		}
	}
}

func TestOpenAIRequestControls(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config CompletionConfig
	}{
		{name: "default"},
		{name: "budget", config: CompletionConfig{MaxTokens: 4096}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := localModelClassifier{api: "openai", endpointURL: "http://127.0.0.1/v1/chat/completions", completion: tc.config, client: &http.Client{Transport: syntheticRoundTripper(func(r *http.Request) (*http.Response, error) {
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatal(err)
				}
				want := 2048
				if tc.config.MaxTokens > 0 {
					want = tc.config.MaxTokens
				}
				if req["max_tokens"] != float64(want) {
					t.Errorf("budget = %v", req["max_tokens"])
				}
				for _, field := range []string{"reasoning", "reasoning_effort"} {
					if _, ok := req[field]; ok {
						t.Errorf("unexpected %s", field)
					}
				}
				return syntheticHTTPResponse(r, 200, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"scene_summary\":\"Synthetic plate.\"}"}}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`), nil
			})}}
			path := filepath.Join(t.TempDir(), "synthetic.jpeg")
			if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
			result, err := c.classify(context.Background(), path)
			if err != nil || result.Payload["scene_summary"] != "Synthetic plate." || result.Diagnostics.Usage.TotalTokens != 30 {
				t.Fatalf("result=%+v error=%v", result, err)
			}
		})
	}
}

func syntheticHTTPResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestOpenAIProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"422", `{"error":{"message":"reasoning budget unsupported","secret":"private-value"},"usage":{"completion_tokens":12}}`, "HTTP 422", 422},
		{"plain", "unsupported parameter", "HTTP 400", 400},
		{"quoted_credential", `invalid token="private-value with spaces"`, "HTTP 422", 422},
		{"raw_image_echo", `invalid image c3ludGhldGlj`, "HTTP 422", 422},
		{"oversize", strings.Repeat("x", 10000), "HTTP 502", 502},
		{"echo", `{"error":{"message":"invalid token=token-private-value Bearer bearer-private-value data:image/jpeg;base64,c3ludGhldGlj sk-private-value"},"request":{"image":"private-value"}}`, "HTTP 422", 422},
		{"json_echo", `{"error":{"message":"unsupported request: {\"token\":\"private-value\",\"image\":\"private-value\"}"}}`, "HTTP 422", 422},
		{"malformed_envelope", `{"private":"private-value"`, "HTTP 422", 422},
		{"provider_200", `{"error":{"message":"unsupported reasoning"},"usage":{"completion_tokens":12}}`, "completion_tokens", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := localModelClassifier{endpointURL: "http://127.0.0.1/v1/chat/completions", client: &http.Client{Transport: syntheticRoundTripper(func(r *http.Request) (*http.Response, error) {
				return syntheticHTTPResponse(r, tc.status, tc.body), nil
			})}}
			response, err := c.classifyOpenAI(context.Background(), []byte("synthetic"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v", err)
			}
			if strings.Contains(err.Error(), "private-value") {
				t.Fatalf("sensitive echo: %v", err)
			}
			if tc.status != 200 && !strings.Contains(err.Error(), "HTTP") {
				t.Fatalf("missing status: %v", err)
			}
			if tc.name == "422" && (response.Diagnostics.Usage == nil || response.Diagnostics.Usage.CompletionTokens != 12) {
				t.Fatal("lost usage")
			}
		})
	}
}

func TestOpenAIMalformedOutputDiagnostics(t *testing.T) {
	c := localModelClassifier{api: "openai", endpointURL: "http://127.0.0.1/v1/chat/completions", client: &http.Client{Transport: syntheticRoundTripper(func(r *http.Request) (*http.Response, error) {
		return syntheticHTTPResponse(r, 200, `{"choices":[{"finish_reason":"stop","message":{"content":"{private-value}"}}],"usage":{"completion_tokens":10}}`), nil
	})}}
	path := filepath.Join(t.TempDir(), "synthetic.jpeg")
	if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := c.classify(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "completion_tokens") || strings.Contains(err.Error(), "private-value") || result.Diagnostics.Usage.CompletionTokens != 10 {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	c.client.Transport = syntheticRoundTripper(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("transport failure token=private-value")
	})
	result, err = c.classify(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "transport failed") || strings.Contains(err.Error(), "private-value") || result.HTTPResponses != 0 {
		t.Fatalf("result=%+v error=%v", result, err)
	}
}

func TestOpenAITransportErrorPreservesCause(t *testing.T) {
	sensitive := errors.New("sensitiveError Cookie: sessionid=short-secret session=abcd")
	for _, cause := range []error{context.Canceled, sensitive, fmt.Errorf("loopback guard: %w", sensitive)} {
		c := localModelClassifier{endpointURL: "http://127.0.0.1/v1/chat/completions", client: &http.Client{Transport: syntheticRoundTripper(func(*http.Request) (*http.Response, error) { return nil, cause })}}
		_, err := c.classifyOpenAI(context.Background(), []byte("synthetic"))
		if !errors.Is(err, cause) {
			t.Errorf("lost transport cause: %v", err)
		}
		if cause != context.Canceled && !errors.Is(err, sensitive) {
			t.Errorf("lost nested sentinel: %v", err)
		}
		if err == nil || !strings.Contains(err.Error(), "call local model:") || strings.Contains(err.Error(), sensitive.Error()) || strings.Contains(err.Error(), "short-secret") || strings.Contains(err.Error(), "abcd") {
			t.Errorf("unsafe or missing displayed context: %v", err)
		}
	}
}
