package stt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type XosumClient struct {
	apiKey  string
	jobType string
	client  *http.Client
}

func NewXosumClient(apiKey, jobType string, timeout time.Duration) (*XosumClient, error) {
	if apiKey == "" {
		return nil, errors.New("xosum API key is required")
	}
	if jobType == "" {
		jobType = "single_voice"
	}
	return &XosumClient{
		apiKey:  apiKey,
		jobType: jobType,
		client:  &http.Client{Timeout: timeout},
	}, nil
}

func (c *XosumClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	uploadPath, cleanup, err := ensureMP3(ctx, audioPath)
	if err != nil {
		return "", err
	}
	if cleanup != nil {
		defer cleanup()
	}

	docID, uploadURL, err := c.createTranscription(ctx)
	if err != nil {
		return "", err
	}
	if err := c.uploadFile(ctx, uploadURL, uploadPath); err != nil {
		return "", err
	}
	return "", &AsyncError{DocID: docID}
}

func (c *XosumClient) createTranscription(ctx context.Context) (string, string, error) {
	payload := map[string]interface{}{
		"type": c.jobType,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://app.xosum.am/api/createTranscription", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", "", fmt.Errorf("xosum createTranscription error: %s", string(responseBody))
	}

	var parsed struct {
		DocID     string `json:"docId"`
		UploadURL string `json:"uploadUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", "", err
	}
	if parsed.DocID == "" || parsed.UploadURL == "" {
		return "", "", errors.New("xosum missing docId or uploadUrl")
	}
	return parsed.DocID, parsed.UploadURL, nil
}

func (c *XosumClient) uploadFile(ctx context.Context, uploadURL, audioPath string) error {
	file, err := os.Open(audioPath)
	if err != nil {
		return err
	}
	defer file.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, file)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "audio/mpeg")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("xosum upload error: %s", string(responseBody))
	}
	return nil
}

func ensureMP3(ctx context.Context, audioPath string) (string, func(), error) {
	ext := strings.ToLower(filepath.Ext(audioPath))
	if ext == ".mp3" {
		return audioPath, nil, nil
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return "", nil, errors.New("xosum requires mp3 input; ffmpeg not found")
	}
	tmpPath := audioPath + ".mp3"
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-i", audioPath, "-vn", "-acodec", "libmp3lame", "-ar", "44100", "-ac", "1", tmpPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("ffmpeg convert error: %s", string(output))
	}
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	return tmpPath, cleanup, nil
}
