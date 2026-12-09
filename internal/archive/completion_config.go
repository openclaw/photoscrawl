package archive

import (
	"fmt"
	"os"
	"strconv"
)

type CompletionConfig struct {
	MaxTokens int `json:"max_tokens"`
}

func ResolveCompletionConfig(overrides map[string]string) (CompletionConfig, error) {
	raw := os.Getenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS")
	override, explicit := overrides["local-model-max-tokens"]
	if explicit {
		raw = override
	}
	config := CompletionConfig{MaxTokens: 2048}
	if raw != "" || explicit {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return CompletionConfig{}, fmt.Errorf("local-model-max-tokens must be a positive integer")
		}
		config.MaxTokens = n
	}
	return config.normalized()
}

func (c CompletionConfig) normalized() (CompletionConfig, error) {
	if c.MaxTokens == 0 {
		c.MaxTokens = 2048
	}
	if c.MaxTokens < 0 {
		return c, fmt.Errorf("local-model-max-tokens must be a positive integer")
	}
	return c, nil
}
