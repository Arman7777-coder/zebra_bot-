package app

import (
	"strings"
	"testing"

	"taxi-ai-backend/internal/config"
)

func TestValidateConfigMissingOpenAIKey(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.STTProvider = "mock"
	cfg.LLMProvider = "openai"
	cfg.OpenAIAPIKey = ""

	_, err := ValidateConfig(cfg)
	if err == nil {
		t.Fatal("expected error for missing OPENAI_API_KEY")
	}
}

func TestValidateConfigMultiSTTWarnings(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.STTProvider = "multi"
	cfg.ElevenLabsAPIKey = "test"
	cfg.XosumAPIKey = ""
	cfg.LLMProvider = "mock"
	cfg.MapProvider = "none"

	warnings, err := ValidateConfig(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsWarning(warnings, "XOSUM_API_KEY") {
		t.Fatalf("expected warning about XOSUM_API_KEY, got: %v", warnings)
	}
}

func TestValidateConfigTaxiHTTPRequiresBaseURL(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.STTProvider = "mock"
	cfg.LLMProvider = "mock"
	cfg.TaxiProvider = "http"
	cfg.TaxiAPIBaseURL = ""

	_, err := ValidateConfig(cfg)
	if err == nil {
		t.Fatal("expected error for missing TAXI_API_BASE_URL")
	}
}

func containsWarning(items []string, needle string) bool {
	for _, item := range items {
		if strings.Contains(item, needle) {
			return true
		}
	}
	return false
}
