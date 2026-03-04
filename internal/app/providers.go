package app

import (
	"errors"
	"strings"

	"taxi-ai-backend/internal/config"
	"taxi-ai-backend/internal/services/llm"
	"taxi-ai-backend/internal/services/maps"
	"taxi-ai-backend/internal/services/stt"
	"taxi-ai-backend/internal/services/taxi"
)

func buildSTT(cfg config.Config) (stt.Client, error) {
	switch stt.Provider(cfg.STTProvider) {
	case stt.ProviderMulti:
		// Default client for EN/RU (auto-detect).
		var defaultClient stt.Client
		var armenianClient stt.Client
		var err error
		if cfg.ElevenLabsAPIKey != "" {
			defaultClient, err = stt.NewElevenLabsClient(cfg.ElevenLabsAPIKey, cfg.ElevenLabsModelID, cfg.ElevenLabsLanguage, cfg.RequestTimeout)
			if err != nil {
				return nil, err
			}
		}
		if cfg.XosumAPIKey != "" {
			armenianClient, err = stt.NewXosumClient(cfg.XosumAPIKey, cfg.XosumJobType, cfg.RequestTimeout)
			if err != nil {
				return nil, err
			}
		}
		if defaultClient == nil && armenianClient == nil {
			return nil, errors.New("no STT clients configured for multi provider")
		}
		return stt.NewMultiClient(defaultClient, armenianClient), nil
	case stt.ProviderGoogle:
		return stt.NewGoogleClient(cfg.GoogleSTTAPIKey, cfg.RequestTimeout)
	case stt.ProviderElevenLabs:
		return stt.NewElevenLabsClient(cfg.ElevenLabsAPIKey, cfg.ElevenLabsModelID, cfg.ElevenLabsLanguage, cfg.RequestTimeout)
	case stt.ProviderWav:
		return stt.NewWavClient(cfg.WavAccessToken, cfg.WavProjectID, cfg.WavLanguage, cfg.WavNumSpeakers, cfg.RequestTimeout)
	case stt.ProviderXosum:
		return stt.NewXosumClient(cfg.XosumAPIKey, cfg.XosumJobType, cfg.RequestTimeout)
	case stt.ProviderMock:
		return stt.NewMockClient(), nil
	default:
		return stt.NewMockClient(), nil
	}
}

func buildLLM(cfg config.Config) (llm.Client, error) {
	switch cfg.LLMProvider {
	case "openai":
		return llm.NewOpenAIClient(cfg.OpenAIAPIKey, cfg.OpenAIModel, cfg.RequestTimeout, llm.OpenAIOptions{
			ToolChoice:  cfg.LLMToolChoice,
			Temperature: cfg.LLMTemperature,
			TopP:        cfg.LLMTopP,
			MaxTokens:   cfg.LLMMaxTokens,
		})
	case "local":
		return llm.NewOpenAICompatibleClient(cfg.LocalLLMBaseURL, cfg.LocalLLMAPIKey, cfg.LocalLLMModel, cfg.RequestTimeout, llm.OpenAIOptions{
			ToolChoice:  cfg.LLMToolChoice,
			Temperature: cfg.LLMTemperature,
			TopP:        cfg.LLMTopP,
			MaxTokens:   cfg.LLMMaxTokens,
		})
	case "mock":
		return llm.NewMockClient(), nil
	default:
		return llm.NewMockClient(), nil
	}
}

func buildTaxi(cfg config.Config) (taxi.Client, error) {
	switch cfg.TaxiProvider {
	case "http":
		return taxi.NewHTTPClient(cfg.TaxiAPIBaseURL, cfg.TaxiAPIToken, cfg.TaxiAPICallPath, cfg.RequestTimeout)
	case "mock":
		return taxi.NewMockClient(), nil
	default:
		return taxi.NewMockClient(), nil
	}
}

func buildMaps(cfg config.Config) (maps.Client, error) {
	switch strings.ToLower(cfg.MapProvider) {
	case "mapbox":
		if cfg.MapboxAccessToken == "" {
			return nil, errors.New("MAPBOX_ACCESS_TOKEN not set")
		}
		return maps.NewMapboxClient(cfg.MapboxAccessToken, cfg.RequestTimeout)
	case "google":
		if cfg.GoogleMapsAPIKey == "" {
			return nil, errors.New("GOOGLE_MAPS_API_KEY not set")
		}
		return maps.NewGoogleClient(cfg.GoogleMapsAPIKey, cfg.GoogleMapsRadius, cfg.GoogleMapsDefaultLat, cfg.GoogleMapsDefaultLng, cfg.RequestTimeout)
	default:
		return nil, errors.New("invalid MAP_PROVIDER, use google or mapbox")
	}
}
