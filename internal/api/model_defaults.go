package api

import (
	"strings"

	"github.com/simonbalfe/flockr/internal/llm"
)

const googleDefaultModel = "google-ai-ultra/gemini-4-neon"

func defaultModelForProvider(provider string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", "pi", "codex", "openai-codex":
		return llm.DefaultModel, true
	case "google-ai-ultra":
		return googleDefaultModel, true
	}
	return "", false
}
