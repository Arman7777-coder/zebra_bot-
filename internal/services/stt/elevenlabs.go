package stt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type ElevenLabsClient struct {
	apiKey       string
	modelID      string
	languageCode string
	client       *http.Client
}

func NewElevenLabsClient(apiKey, modelID, languageCode string, timeout time.Duration) (*ElevenLabsClient, error) {
	if apiKey == "" {
		return nil, errors.New("ElevenLabs API key is required")
	}
	if modelID == "" {
		modelID = "scribe_v1"
	}

	return &ElevenLabsClient{
		apiKey:       apiKey,
		modelID:      modelID,
		languageCode: languageCode,
		client:       &http.Client{Timeout: timeout},
	}, nil
}

func (c *ElevenLabsClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	file, err := os.Open(audioPath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	if err := writer.WriteField("model_id", c.modelID); err != nil {
		return "", err
	}
	if c.languageCode != "" {
		if err := writer.WriteField("language_code", c.languageCode); err != nil {
			return "", err
		}
	}

	part, err := writer.CreateFormFile("file", filepath.Base(audioPath))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, file); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.elevenlabs.io/v1/speech-to-text", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("xi-api-key", c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("ElevenLabs STT error: %s", string(responseBody))
	}

	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if parsed.Text == "" {
		return "", errors.New("no transcription text")
	}
	return parsed.Text, nil
}
