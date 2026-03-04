package app

import (
	"errors"
	"fmt"
	"strings"

	"taxi-ai-backend/internal/config"
	"taxi-ai-backend/internal/services/stt"
)

func ValidateConfig(cfg config.Config) ([]string, error) {
	var warnings []string
	var errs []string

	if strings.TrimSpace(cfg.Port) == "" {
		errs = append(errs, "PORT is required")
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		errs = append(errs, "DATABASE_URL is required")
	}

	llmProvider := strings.ToLower(strings.TrimSpace(cfg.LLMProvider))
	switch llmProvider {
	case "openai":
		if strings.TrimSpace(cfg.OpenAIAPIKey) == "" {
			errs = append(errs, "OPENAI_API_KEY is required for LLM_PROVIDER=openai")
		}
	case "local":
		if strings.TrimSpace(cfg.LocalLLMBaseURL) == "" {
			errs = append(errs, "LOCAL_LLM_BASE_URL is required for LLM_PROVIDER=local")
		}
		if strings.TrimSpace(cfg.LocalLLMModel) == "" {
			errs = append(errs, "LOCAL_LLM_MODEL is required for LLM_PROVIDER=local")
		}
	case "mock", "":
		// ok
	default:
		warnings = append(warnings, fmt.Sprintf("unknown LLM_PROVIDER %q; defaulting to mock", cfg.LLMProvider))
	}

	switch stt.Provider(strings.ToLower(strings.TrimSpace(cfg.STTProvider))) {
	case stt.ProviderMulti:
		if strings.TrimSpace(cfg.ElevenLabsAPIKey) == "" && strings.TrimSpace(cfg.XosumAPIKey) == "" {
			errs = append(errs, "STT_PROVIDER=multi requires ELEVENLABS_API_KEY and/or XOSUM_API_KEY")
		}
		if strings.TrimSpace(cfg.ElevenLabsAPIKey) == "" {
			warnings = append(warnings, "ELEVENLABS_API_KEY not set; multi STT will skip ElevenLabs")
		}
		if strings.TrimSpace(cfg.XosumAPIKey) == "" {
			warnings = append(warnings, "XOSUM_API_KEY not set; multi STT will skip Xosum")
		}
	case stt.ProviderGoogle:
		if strings.TrimSpace(cfg.GoogleSTTAPIKey) == "" {
			errs = append(errs, "GOOGLE_STT_API_KEY is required for STT_PROVIDER=google")
		}
	case stt.ProviderElevenLabs:
		if strings.TrimSpace(cfg.ElevenLabsAPIKey) == "" {
			errs = append(errs, "ELEVENLABS_API_KEY is required for STT_PROVIDER=elevenlabs")
		}
	case stt.ProviderWav:
		if strings.TrimSpace(cfg.WavAccessToken) == "" {
			errs = append(errs, "WAV_ACCESS_TOKEN is required for STT_PROVIDER=wav")
		}
		if strings.TrimSpace(cfg.WavProjectID) == "" {
			errs = append(errs, "WAV_PROJECT_ID is required for STT_PROVIDER=wav")
		}
	case stt.ProviderXosum:
		if strings.TrimSpace(cfg.XosumAPIKey) == "" {
			errs = append(errs, "XOSUM_API_KEY is required for STT_PROVIDER=xosum")
		}
	case stt.ProviderMock, "":
		// ok
	default:
		warnings = append(warnings, fmt.Sprintf("unknown STT_PROVIDER %q; defaulting to mock", cfg.STTProvider))
	}

	taxiProvider := strings.ToLower(strings.TrimSpace(cfg.TaxiProvider))
	switch taxiProvider {
	case "http":
		if strings.TrimSpace(cfg.TaxiAPIBaseURL) == "" {
			errs = append(errs, "TAXI_API_BASE_URL is required for TAXI_PROVIDER=http")
		}
	case "mock", "":
		// ok
	default:
		warnings = append(warnings, fmt.Sprintf("unknown TAXI_PROVIDER %q; defaulting to mock", cfg.TaxiProvider))
	}

	mapProvider := strings.ToLower(strings.TrimSpace(cfg.MapProvider))
	switch mapProvider {
	case "google":
		if strings.TrimSpace(cfg.GoogleMapsAPIKey) == "" {
			warnings = append(warnings, "GOOGLE_MAPS_API_KEY not set; maps will be disabled")
		}
	case "mapbox":
		if strings.TrimSpace(cfg.MapboxAccessToken) == "" {
			warnings = append(warnings, "MAPBOX_ACCESS_TOKEN not set; maps will be disabled")
		}
	case "", "none":
		warnings = append(warnings, "MAP_PROVIDER not set; maps will be disabled")
	default:
		warnings = append(warnings, fmt.Sprintf("unknown MAP_PROVIDER %q; maps will be disabled", cfg.MapProvider))
	}

	return warnings, joinErrors(errs)
}

func joinErrors(items []string) error {
	if len(items) == 0 {
		return nil
	}
	return errors.New("invalid configuration: " + strings.Join(items, "; "))
}
