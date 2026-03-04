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
	"strconv"
	"time"
)

type WavClient struct {
	accessToken string
	projectID   string
	language    string
	numSpeakers int
	client      *http.Client
}

func NewWavClient(accessToken, projectID, language string, numSpeakers int, timeout time.Duration) (*WavClient, error) {
	if accessToken == "" {
		return nil, errors.New("WAV access token is required")
	}
	if projectID == "" {
		return nil, errors.New("WAV project ID is required")
	}
	if language == "" {
		language = "hy"
	}
	if numSpeakers <= 0 {
		numSpeakers = 1
	}
	return &WavClient{
		accessToken: accessToken,
		projectID:   projectID,
		language:    language,
		numSpeakers: numSpeakers,
		client:      &http.Client{Timeout: timeout},
	}, nil
}

func (c *WavClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	file, err := os.Open(audioPath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	if err := writer.WriteField("project_id", c.projectID); err != nil {
		return "", err
	}
	if c.language != "" {
		if err := writer.WriteField("language", c.language); err != nil {
			return "", err
		}
	}
	if c.numSpeakers > 0 {
		if err := writer.WriteField("num_speakers", strconv.Itoa(c.numSpeakers)); err != nil {
			return "", err
		}
	}

	part, err := writer.CreateFormFile("audio_file", filepath.Base(audioPath))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, file); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://wav.am/transcribe_audio/", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", c.accessToken)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("WAV STT error: %s", string(responseBody))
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
