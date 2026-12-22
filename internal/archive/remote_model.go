package archive

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	repoPrompts "github.com/openclaw/photoscrawl/prompts"
)

const (
	remoteRequestLimit  = 22 << 20
	remoteResponseLimit = 1 << 20
)

func remoteTransport() *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Protocols:              protocols,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
		TLSHandshakeTimeout:    15 * time.Second,
	}
}

func remoteRequest(ctx context.Context, plan UploadPlan, asset UploadPlanAsset, data []byte, token string) (*http.Request, error) {
	if len(data) == 0 || len(data) > uploadPlanMaxImageBytes {
		return nil, errors.New("image outside remote size limit")
	}
	if int64(len(data)) != asset.UploadBytes || uploadDigest(data) != asset.UploadSHA256 {
		return nil, errors.New("image does not match reviewed upload bytes")
	}
	payload := openAIChatCompletionRequest{
		Model: plan.Model,
		Messages: []openAIChatMessage{{
			Role: "user",
			Content: []openAIChatMessagePart{
				{Type: "text", Text: repoPrompts.LocalMultimodalObservationsV1},
				{Type: "image_url", ImageURL: &openAIChatImageURLPart{URL: "data:" + asset.MediaType + ";base64," + base64.StdEncoding.EncodeToString(data)}},
			},
		}},
		Temperature: 0.1,
		MaxTokens:   2048,
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > remoteRequestLimit {
		return nil, errors.New("remote request exceeds size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, plan.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid remote endpoint")
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

type remoteCompletion struct {
	observations  []contentObservation
	reportedModel string
	status        int
	outcome       string
	raw           string
	payload       map[string]any
}

func sendRemote(transport http.RoundTripper, req *http.Request, requestedModel, token string) (remoteCompletion, error) {
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return remoteCompletion{outcome: "transport_failed"}, errors.New("remote model transport failed")
	}
	defer resp.Body.Close()
	result := remoteCompletion{status: resp.StatusCode, outcome: "http_error"}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return result, fmt.Errorf("remote model HTTP %d", resp.StatusCode)
	}
	result.outcome = "invalid_completion"
	body, err := io.ReadAll(io.LimitReader(resp.Body, remoteResponseLimit+1))
	if err != nil || len(body) > remoteResponseLimit {
		return result, errors.New("remote response unreadable or oversized")
	}
	var completion struct {
		Model   *string `json:"model"`
		Error   any     `json:"error"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role         string            `json:"role"`
				Content      string            `json:"content"`
				Refusal      any               `json:"refusal"`
				ToolCalls    []json.RawMessage `json:"tool_calls"`
				FunctionCall any               `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
	}
	if !uniqueJSON(body) || json.Unmarshal(body, &completion) != nil || completion.Error != nil || len(completion.Choices) != 1 || completion.Choices[0].FinishReason != "stop" {
		return result, errors.New("remote model did not return a single complete response")
	}
	if completion.Model != nil {
		if *completion.Model != requestedModel {
			return result, errors.New("remote model ID differs from the reviewed selection")
		}
		result.reportedModel = requestedModel
	}
	message := completion.Choices[0].Message
	if (message.Role != "" && message.Role != "assistant") || message.Refusal != nil || len(message.ToolCalls) != 0 || message.FunctionCall != nil {
		return result, errors.New("remote model did not supply an observation")
	}
	payload := remoteObservations(message.Content, token)
	if payload == nil {
		return result, errors.New("remote model returned invalid observations")
	}
	observations := observationsFromPayload(payload)
	for _, observation := range observations {
		for _, term := range observationTerms(observation) {
			if strings.Contains(term, token) {
				return result, errors.New("remote model returned invalid observations")
			}
		}
	}
	result.outcome, result.raw, result.payload = "classified", message.Content, payload
	result.observations = observations
	return result, nil
}

var remotePromptFragments = func() []string {
	fragments := []string{"return only valid compact", "do not use markdown fences", "describe only visible evidence", "use candidates, not truth", "keys:"}
	for _, field := range strings.Split(repoPrompts.LocalMultimodalObservationsV1, "\n- ")[1:] {
		_, description, found := strings.Cut(field, ":")
		if found {
			text := strings.Join(strings.Fields(description), " ")
			fragments = append(fragments, strings.ToLower(strings.TrimSuffix(text, ".")))
		}
	}
	return fragments
}()

func remoteObservations(raw, token string) map[string]any {
	var payload map[string]any
	if len(raw) > 64<<10 || strings.Contains(raw, token) || !uniqueJSON([]byte(raw)) || json.Unmarshal([]byte(raw), &payload) != nil || len(payload) != 10 {
		return nil
	}
	validText := func(v any) bool {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" || strings.Contains(s, token) {
			return false
		}
		normalized := strings.Join(strings.Fields(s), " ")
		lower := strings.ToLower(normalized)
		for _, fragment := range remotePromptFragments {
			if strings.Contains(lower, fragment) {
				return false
			}
		}
		return !strings.Contains(normalized, token)
	}
	visible, present := payload["visible_text_summary"]
	if !validText(payload["scene_summary"]) || !validText(payload["people_presence"]) || !present || (visible != nil && !validText(visible)) {
		return nil
	}
	for _, name := range []string{"place_candidates", "landmark_candidates", "merchant_or_venue_candidates", "food_or_objects", "privacy_sensitivity", "cluster_terms", "uncertainties"} {
		items, ok := payload[name].([]any)
		if !ok || len(items) > 64 {
			return nil
		}
		for _, item := range items {
			if !validText(item) {
				return nil
			}
		}
	}
	return payload
}

func uniqueJSON(data []byte) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		tok, err := decoder.Token()
		if err != nil || depth > 16 {
			return false
		}
		if tok != json.Delim('{') && tok != json.Delim('[') {
			return true
		}
		keys := make(map[string]bool)
		for decoder.More() {
			if tok == json.Delim('{') {
				key, err := decoder.Token()
				if err != nil {
					return false
				}
				name := strings.ToUpper(key.(string))
				if keys[name] {
					return false
				}
				keys[name] = true
			}
			if !value(depth + 1) {
				return false
			}
		}
		_, err = decoder.Token()
		return err == nil
	}
	return value(0)
}
