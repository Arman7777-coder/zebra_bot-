package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type OpenAIClient struct {
	apiKey      string
	model       string
	baseURL     string
	toolChoice  string
	temperature float64
	topP        float64
	maxTokens   int
	client      *http.Client
}

type OpenAIOptions struct {
	ToolChoice  string
	Temperature float64
	TopP        float64
	MaxTokens   int
}

func NewOpenAIClient(apiKey, model string, timeout time.Duration, opts OpenAIOptions) (*OpenAIClient, error) {
	if apiKey == "" {
		return nil, errors.New("openai API key is required")
	}
	return NewOpenAICompatibleClient("https://api.openai.com/v1", apiKey, model, timeout, opts)
}

func NewOpenAICompatibleClient(baseURL, apiKey, model string, timeout time.Duration, opts OpenAIOptions) (*OpenAIClient, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, errors.New("llm base URL is required")
	}
	if model == "" {
		model = "gpt-5.2-pro"
	}
	if strings.TrimSpace(opts.ToolChoice) == "" {
		opts.ToolChoice = "auto"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &OpenAIClient{
		apiKey:      apiKey,
		model:       model,
		baseURL:     baseURL,
		toolChoice:  opts.ToolChoice,
		temperature: opts.Temperature,
		topP:        opts.TopP,
		maxTokens:   opts.MaxTokens,
		client:      &http.Client{Timeout: timeout},
	}, nil
}

func (c *OpenAIClient) Decide(ctx context.Context, input Input) (Decision, error) {
	messages := []map[string]string{
		{
			"role":    "system",
			"content": systemPrompt(input.Language),
		},
		{
			"role":    "system",
			"content": buildContextPrompt(input),
		},
		{
			"role":    "user",
			"content": strings.TrimSpace(input.Transcript),
		},
	}

	payload := map[string]interface{}{
		"model":       c.model,
		"messages":    messages,
		"tools":       toolDefinitions(),
		"tool_choice": c.toolChoice,
	}
	if c.temperature >= 0 {
		payload["temperature"] = c.temperature
	}
	if c.topP > 0 {
		payload["top_p"] = c.topP
	}
	if c.maxTokens > 0 {
		payload["max_tokens"] = c.maxTokens
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Decision{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Decision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return Decision{}, fmt.Errorf("openai error: %s", string(responseBody))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return Decision{}, err
	}
	if len(parsed.Choices) == 0 {
		return Decision{}, errors.New("openai returned no choices")
	}

	msg := parsed.Choices[0].Message
	if len(msg.ToolCalls) == 0 {
		return Decision{
			Action:  "reply_user",
			Message: "Խնդրում եմ հստակ ասեք ինչ եք ուզում։ Տաքսի կանչե՞մ։",
		}, nil
	}

	call := msg.ToolCalls[0]
	return parseToolCall(call.Function.Name, call.Function.Arguments)
}

func (c *OpenAIClient) TransliterateAddress(ctx context.Context, input string) (string, error) {
	text := strings.TrimSpace(input)
	if text == "" {
		return "", errors.New("empty input")
	}
	messages := []map[string]string{
		{
			"role":    "system",
			"content": "You transliterate Armenian address text into Latin letters for map search. Keep numbers and punctuation. Return only the transliteration.",
		},
		{
			"role":    "user",
			"content": text,
		},
	}
	payload := map[string]interface{}{
		"model":       c.model,
		"messages":    messages,
		"temperature": 0,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("openai error: %s", string(responseBody))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("openai returned no choices")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

func (c *OpenAIClient) NormalizeArmenian(ctx context.Context, input string) (string, error) {
	text := strings.TrimSpace(input)
	if text == "" {
		return "", errors.New("empty input")
	}
	messages := []map[string]string{
		{
			"role":    "system",
			"content": "Normalize colloquial Armenian into standard Armenian. Preserve names, places, addresses, numbers. Do not translate to English. If the text is Armenian written in Latin letters, convert to Armenian script. Keep taxi request verbs as verbs (e.g., \"կանչի գնանք\" -> \"տաքսի կանչիր, գնանք\"). Do not invent or guess addresses. Return only the normalized text.",
		},
		{
			"role":    "user",
			"content": text,
		},
	}
	payload := map[string]interface{}{
		"model":       c.model,
		"messages":    messages,
		"temperature": 0,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("openai error: %s", string(responseBody))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("openai returned no choices")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

func (c *OpenAIClient) InterpretIntent(ctx context.Context, input IntentInput) (IntentInterpretation, error) {
	if strings.TrimSpace(input.Transcript) == "" {
		return IntentInterpretation{}, errors.New("empty input")
	}
	payloadInput := map[string]interface{}{
		"transcript": input.Transcript,
		"addresses":  input.Addresses,
	}
	raw, err := json.Marshal(payloadInput)
	if err != nil {
		return IntentInterpretation{}, err
	}
	messages := []map[string]string{
		{
			"role":    "system",
			"content": "You interpret Armenian taxi requests. Return ONLY JSON with fields: normalized_text (string), taxi_intent (boolean), home_role (\"to\",\"from\",\"unknown\"), custom_label (string), place_type (string). Rules: If phrase includes \"տաքսի\" or \"կանչ\" it's taxi_intent. If message says \"տուն\" and words before it are NOT a person name/kinship/saved label, set home_role=\"to\" and custom_label=\"\". Never treat verbs like \"կանչի\" \"գնանք\" \"երթանք\" as labels. Use saved labels if they appear. place_type must be one of: cafe, restaurant, bar, pharmacy, hospital, gas station, supermarket, bank, school, airport; otherwise empty. Normalize dialect into standard Armenian in normalized_text. Do not invent addresses.",
		},
		{
			"role":    "user",
			"content": string(raw),
		},
	}
	payload := map[string]interface{}{
		"model":       c.model,
		"messages":    messages,
		"temperature": 0,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return IntentInterpretation{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return IntentInterpretation{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return IntentInterpretation{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(resp.Body)
		return IntentInterpretation{}, fmt.Errorf("openai error: %s", string(responseBody))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return IntentInterpretation{}, err
	}
	if len(parsed.Choices) == 0 {
		return IntentInterpretation{}, errors.New("openai returned no choices")
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var intent IntentInterpretation
	if err := json.Unmarshal([]byte(content), &intent); err != nil {
		return IntentInterpretation{}, err
	}
	intent.NormalizedText = strings.TrimSpace(intent.NormalizedText)
	intent.CustomLabel = strings.TrimSpace(intent.CustomLabel)
	intent.PlaceType = strings.TrimSpace(intent.PlaceType)
	intent.HomeRole = strings.TrimSpace(intent.HomeRole)
	return intent, nil
}

func parseToolCall(name, args string) (Decision, error) {
	switch name {
	case "call_taxi":
		var payload struct {
			FromAddress     string `json:"from_address"`
			ToAddress       string `json:"to_address"`
			AddressTypeFrom string `json:"address_type_from"`
			AddressTypeTo   string `json:"address_type_to"`
			Message         string `json:"message"`
		}
		if err := json.Unmarshal([]byte(args), &payload); err != nil {
			return Decision{}, err
		}
		return Decision{
			Action:          "call_taxi",
			Message:         payload.Message,
			FromAddress:     payload.FromAddress,
			ToAddress:       payload.ToAddress,
			AddressTypeFrom: payload.AddressTypeFrom,
			AddressTypeTo:   payload.AddressTypeTo,
		}, nil
	case "save_address":
		var payload struct {
			Type      string `json:"type"`
			Label     string `json:"label"`
			Address   string `json:"address"`
			IsDefault bool   `json:"is_default"`
			Message   string `json:"message"`
		}
		if err := json.Unmarshal([]byte(args), &payload); err != nil {
			return Decision{}, err
		}
		return Decision{
			Action:  "save_address",
			Message: payload.Message,
			SaveAddress: &SaveAddress{
				Type:      payload.Type,
				Label:     payload.Label,
				Address:   payload.Address,
				IsDefault: payload.IsDefault,
			},
		}, nil
	case "ask_clarification":
		var payload struct {
			Question      string   `json:"question"`
			MissingFields []string `json:"missing_fields"`
		}
		if err := json.Unmarshal([]byte(args), &payload); err != nil {
			return Decision{}, err
		}
		return Decision{
			Action:        "ask_clarification",
			Message:       payload.Question,
			MissingFields: payload.MissingFields,
		}, nil
	case "list_addresses":
		return Decision{Action: "list_addresses"}, nil
	case "set_default_address":
		var payload struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(args), &payload); err != nil {
			return Decision{}, err
		}
		return Decision{Action: "set_default_address", Message: payload.Message, AddressTypeFrom: payload.Type}, nil
	case "reply_user":
		var payload struct {
			Answer   string `json:"answer"`
			Followup string `json:"followup"`
		}
		if err := json.Unmarshal([]byte(args), &payload); err != nil {
			return Decision{}, err
		}
		message := strings.TrimSpace(payload.Answer)
		if payload.Followup != "" {
			if message != "" {
				message += " "
			}
			message += strings.TrimSpace(payload.Followup)
		}
		return Decision{Action: "reply_user", Message: message}, nil
	default:
		return Decision{}, fmt.Errorf("unknown tool call: %s", name)
	}
}
