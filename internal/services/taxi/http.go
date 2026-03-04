package taxi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

type HTTPClient struct {
	baseURL  string
	token    string
	callPath string
	client   *http.Client
}

func NewHTTPClient(baseURL, token, callPath string, timeout time.Duration) (*HTTPClient, error) {
	if baseURL == "" {
		return nil, errors.New("taxi API base URL is required")
	}
	if callPath == "" {
		callPath = "/call"
	}

	return &HTTPClient{
		baseURL:  baseURL,
		token:    token,
		callPath: callPath,
		client:   &http.Client{Timeout: timeout},
	}, nil
}

func (c *HTTPClient) CallTaxi(ctx context.Context, fromAddress, toAddress string) (CallResult, error) {
	payload := map[string]string{
		"from": fromAddress,
		"to":   toAddress,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return CallResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+c.callPath, bytes.NewReader(body))
	if err != nil {
		return CallResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return CallResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return CallResult{}, fmt.Errorf("taxi API error: %s", string(responseBody))
	}

	var parsed struct {
		OrderNumber string `json:"order_number"`
		ETA         string `json:"eta"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return CallResult{}, err
	}

	return CallResult{OrderNumber: parsed.OrderNumber, ETA: parsed.ETA}, nil
}
