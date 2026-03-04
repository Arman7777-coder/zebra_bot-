package config

import "time"

type Config struct {
	Port                 string
	DatabaseURL          string
	RedisURL             string
	AudioDir             string
	STTProvider          string
	MapProvider          string
	GoogleSTTAPIKey      string
	ElevenLabsAPIKey     string
	ElevenLabsModelID    string
	ElevenLabsLanguage   string
	WavAccessToken       string
	WavProjectID         string
	WavLanguage          string
	WavNumSpeakers       int
	XosumAPIKey          string
	XosumJobType         string
	XosumWebhookSecret   string
	LLMProvider          string
	OpenAIAPIKey         string
	OpenAIModel          string
	LocalLLMBaseURL      string
	LocalLLMModel        string
	LocalLLMAPIKey       string
	LLMToolChoice        string
	LLMTemperature       float64
	LLMTopP              float64
	LLMMaxTokens         int
	CustomNameListPath   string
	LLMOnly              bool
	TaxiProvider         string
	TaxiAPIBaseURL       string
	TaxiAPIToken         string
	TaxiAPICallPath      string
	MaxAddressesPerUser  int
	AllowTestSeed        bool
	ConversationTTL      time.Duration
	RequestTimeout       time.Duration
	GoogleMapsAPIKey     string
	GoogleMapsRadius     int
	GoogleMapsDefaultLat float64
	GoogleMapsDefaultLng float64
	MapboxAccessToken    string
	AuthHMACSecret       string
	AuthHMACTimeWindow   time.Duration
	WSAllowedOrigins     string
}

func DefaultConfig() Config {
	return Config{
		Port:                 getEnv("PORT", "8080"),
		DatabaseURL:          getEnv("DATABASE_URL", "taxi_user:StrongPassword123!@tcp(localhost:3306)/taxi_ai?parseTime=true"),
		RedisURL:             getEnv("REDIS_URL", "localhost:6379"),
		AudioDir:             getEnv("AUDIO_DIR", "./tmp/audio"),
		STTProvider:          getEnv("STT_PROVIDER", "multi"),
		MapProvider:          getEnv("MAP_PROVIDER", "google"),
		GoogleSTTAPIKey:      getEnv("GOOGLE_STT_API_KEY", ""),
		ElevenLabsAPIKey:     getEnv("ELEVENLABS_API_KEY", ""),
		ElevenLabsModelID:    getEnv("ELEVENLABS_MODEL_ID", "scribe_v1"),
		ElevenLabsLanguage:   getEnv("ELEVENLABS_LANGUAGE_CODE", ""),
		WavAccessToken:       getEnv("WAV_ACCESS_TOKEN", ""),
		WavProjectID:         getEnv("WAV_PROJECT_ID", ""),
		WavLanguage:          getEnv("WAV_LANGUAGE", "hy"),
		WavNumSpeakers:       getEnvInt("WAV_NUM_SPEAKERS", 1),
		XosumAPIKey:          getEnv("XOSUM_API_KEY", ""),
		XosumJobType:         getEnv("XOSUM_JOB_TYPE", "single_voice"),
		XosumWebhookSecret:   getEnv("XOSUM_WEBHOOK_SECRET", ""),
		LLMProvider:          getEnv("LLM_PROVIDER", "local"),
		OpenAIAPIKey:         getEnv("OPENAI_API_KEY", ""),
		OpenAIModel:          getEnv("OPENAI_MODEL", "gpt-5.2-pro"),
		LocalLLMBaseURL:      getEnv("LOCAL_LLM_BASE_URL", "http://127.0.0.1:11434/v1"),
		LocalLLMModel:        getEnv("LOCAL_LLM_MODEL", "qwen2.5:14b-instruct"),
		LocalLLMAPIKey:       getEnv("LOCAL_LLM_API_KEY", ""),
		LLMToolChoice:        getEnv("LLM_TOOL_CHOICE", "auto"),
		LLMTemperature:       getEnvFloat("LLM_TEMPERATURE", 1.0),
		LLMTopP:              getEnvFloat("LLM_TOP_P", 1.0),
		LLMMaxTokens:         getEnvInt("LLM_MAX_TOKENS", 2048),
		CustomNameListPath:   getEnv("CUSTOM_NAME_LIST_PATH", "./data/armenian_names.txt"),
		LLMOnly:              getEnvBool("LLM_ONLY", true),
		TaxiProvider:         getEnv("TAXI_PROVIDER", "mock"),
		TaxiAPIBaseURL:       getEnv("TAXI_API_BASE_URL", ""),
		TaxiAPIToken:         getEnv("TAXI_API_TOKEN", ""),
		TaxiAPICallPath:      getEnv("TAXI_API_CALL_PATH", "/call"),
		MaxAddressesPerUser:  getEnvInt("MAX_ADDRESSES_PER_USER", 10),
		AllowTestSeed:        getEnvBool("ALLOW_TEST_SEED", false),
		ConversationTTL:      getEnvDuration("CONVERSATION_TTL", 15*time.Minute),
		RequestTimeout:       getEnvDuration("REQUEST_TIMEOUT", 20*time.Second),
		GoogleMapsAPIKey:     getEnv("GOOGLE_MAPS_API_KEY", ""),
		GoogleMapsRadius:     getEnvInt("GOOGLE_MAPS_RADIUS_METERS", 2000),
		GoogleMapsDefaultLat: getEnvFloat("GOOGLE_MAPS_DEFAULT_LAT", 40.1872),
		GoogleMapsDefaultLng: getEnvFloat("GOOGLE_MAPS_DEFAULT_LNG", 44.5152),
		MapboxAccessToken:    getEnv("MAPBOX_ACCESS_TOKEN", ""),
		AuthHMACSecret:       getEnv("AUTH_HMAC_SECRET", ""),
		AuthHMACTimeWindow:   getEnvDuration("AUTH_HMAC_WINDOW", 5*time.Minute),
		WSAllowedOrigins:     getEnv("WS_ALLOWED_ORIGINS", ""),
	}
}
