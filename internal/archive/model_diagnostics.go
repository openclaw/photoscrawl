package archive

import (
	"fmt"
)

type CompletionUsage struct {
	PromptTokens            int `json:"prompt_tokens"`
	CompletionTokens        int `json:"completion_tokens"`
	TotalTokens             int `json:"total_tokens"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
}

type CompletionDiagnostics struct {
	FinishReason string           `json:"finish_reason,omitempty"`
	Usage        *CompletionUsage `json:"usage,omitempty"`
}

func (d CompletionDiagnostics) wrap(err error) error {
	if err == nil || (d.FinishReason == "" && d.Usage == nil) {
		return err
	}
	text := ""
	if d.FinishReason != "" {
		text = " finish_reason=" + d.FinishReason
	}
	if u := d.Usage; u != nil {
		text += fmt.Sprintf(" prompt_tokens=%d completion_tokens=%d total_tokens=%d", u.PromptTokens, u.CompletionTokens, u.TotalTokens)
		if u.CompletionTokensDetails != nil {
			text += fmt.Sprintf(" reasoning_tokens=%d", u.CompletionTokensDetails.ReasoningTokens)
		}
	}
	return fmt.Errorf("%w;%s", err, text)
}

func safeFinishReason(reason string) string {
	switch reason {
	case "", "stop", "length", "content_filter", "tool_calls", "function_call":
		return reason
	default:
		return "unknown"
	}
}

type sanitizedTransportError struct {
	message string
	cause   error
}

func (e *sanitizedTransportError) Error() string { return e.message }
func (e *sanitizedTransportError) Unwrap() error { return e.cause }
