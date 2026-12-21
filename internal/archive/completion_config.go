package archive

import (
	"errors"
	"os"
	"strconv"
)

var errInvalidMaxTokens = errors.New("local-model-max-tokens must be a positive integer")

type CompletionConfig struct {
	MaxTokens int `json:"max_tokens"`
}

func ResolveCompletionConfig(override *string) (CompletionConfig, error) {
	raw := os.Getenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS")
	if override != nil {
		raw = *override
	} else if raw == "" {
		return CompletionConfig{}.normalized()
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return CompletionConfig{}, errInvalidMaxTokens
	}
	return CompletionConfig{MaxTokens: n}, nil
}

func (c CompletionConfig) normalized() (CompletionConfig, error) {
	if c.MaxTokens == 0 {
		c.MaxTokens = 2048
	}
	if c.MaxTokens < 0 {
		return c, errInvalidMaxTokens
	}
	return c, nil
}
