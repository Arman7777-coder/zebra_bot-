package stt

import (
	"context"

	"taxi-ai-backend/internal/lang"
)

// MultiClient routes transcription based on detected language from a first-pass transcript.
// Armenian -> armenianClient (e.g., Xosum). Russian/English -> defaultClient (e.g., ElevenLabs).
type MultiClient struct {
	armenianClient Client
	defaultClient  Client
}

func NewMultiClient(defaultClient Client, armenianClient Client) *MultiClient {
	return &MultiClient{
		armenianClient: armenianClient,
		defaultClient:  defaultClient,
	}
}

func (m *MultiClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	if m == nil {
		return "", ErrNoClient
	}
	// If no default client, fall back to Armenian client.
	if m.defaultClient == nil {
		if m.armenianClient != nil {
			return m.armenianClient.Transcribe(ctx, audioPath)
		}
		return "", ErrNoClient
	}

	// First pass: default client (supports EN/RU and gives us text to detect language).
	text, err := m.defaultClient.Transcribe(ctx, audioPath)
	if err != nil {
		// fallback to armenian client if available
		if m.armenianClient != nil {
			return m.armenianClient.Transcribe(ctx, audioPath)
		}
		return "", err
	}
	if lang.Detect(text) == "hy" && m.armenianClient != nil {
		// For Armenian, run the Armenian-optimized client (e.g., Xosum).
		return m.armenianClient.Transcribe(ctx, audioPath)
	}
	return text, nil
}

var ErrNoClient = &NoClientError{}

type NoClientError struct{}

func (e *NoClientError) Error() string {
	return "no STT client configured"
}
