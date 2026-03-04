package stt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

type GoogleClient struct {
	apiKey string
	client *http.Client
}

func NewGoogleClient(apiKey string, timeout time.Duration) (*GoogleClient, error) {
	if apiKey == "" {
		return nil, errors.New("google STT API key is required")
	}

	return &GoogleClient{
		apiKey: apiKey,
		client: &http.Client{Timeout: timeout},
	}, nil
}

func (g *GoogleClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	audio, err := os.ReadFile(audioPath)
	if err != nil {
		return "", err
	}

	payload := map[string]interface{}{
		"config": map[string]interface{}{
			"encoding":                   "MP3",
			"languageCode":               "hy-AM",
			"enableAutomaticPunctuation": true,
		},
		"audio": map[string]interface{}{
			"content": base64.StdEncoding.EncodeToString(audio),
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("https://speech.googleapis.com/v1/speech:recognize?key=%s", g.apiKey),
		bytes.NewReader(body),
	)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := g.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("google STT error: %s", string(responseBody))
	}

	var parsed struct {
		Results []struct {
			Alternatives []struct {
				Transcript string `json:"transcript"`
			} `json:"alternatives"`
		} `json:"results"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}

	if len(parsed.Results) == 0 || len(parsed.Results[0].Alternatives) == 0 {
		return "", errors.New("no transcription results")
	}

	return parsed.Results[0].Alternatives[0].Transcript, nil
}
