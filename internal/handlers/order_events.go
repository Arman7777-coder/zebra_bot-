package handlers

import (
	"fmt"
	"strings"
	"time"

	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/ids"
)

type orderEventUser struct {
	ID    string `json:"id"`
	Phone string `json:"phone"`
}

type orderEventOrder struct {
	ID          string    `json:"id"`
	OrderNumber string    `json:"order_number"`
	FromAddress string    `json:"from_address"`
	ToAddress   string    `json:"to_address"`
	Status      string    `json:"status"`
	ETA         string    `json:"eta,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type orderEvent struct {
	Event      string          `json:"event"`
	Timestamp  time.Time       `json:"timestamp"`
	RequestID  string          `json:"request_id,omitempty"`
	Transcript string          `json:"transcript,omitempty"`
	Language   string          `json:"language,omitempty"`
	User       orderEventUser  `json:"user"`
	Order      orderEventOrder `json:"order"`
}

type assistantQuestionEvent struct {
	Event      string         `json:"event"`
	Timestamp  time.Time      `json:"timestamp"`
	RequestID  string         `json:"request_id,omitempty"`
	Transcript string         `json:"transcript,omitempty"`
	Language   string         `json:"language,omitempty"`
	Action     string         `json:"action,omitempty"`
	Message    string         `json:"message"`
	User       orderEventUser `json:"user"`
}

type assistantMessageEvent struct {
	Event      string         `json:"event"`
	Timestamp  time.Time      `json:"timestamp"`
	RequestID  string         `json:"request_id,omitempty"`
	Transcript string         `json:"transcript,omitempty"`
	Language   string         `json:"language,omitempty"`
	Action     string         `json:"action,omitempty"`
	Message    string         `json:"message,omitempty"`
	Response   map[string]any `json:"response,omitempty"`
	User       orderEventUser `json:"user"`
}

type assistantErrorEvent struct {
	Event     string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	Message   string         `json:"message"`
	Response  map[string]any `json:"response,omitempty"`
	User      orderEventUser `json:"user"`
}

type chatResetEvent struct {
	Event     string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	Message   string         `json:"message"`
	User      orderEventUser `json:"user"`
}

func (h *Handler) createTaxiOrder(user *models.User, fromAddr, toAddr, orderNumber, requestID, transcript, language, eta string) error {
	order := models.TaxiOrder{
		ID:          ids.New(),
		UserID:      user.ID,
		OrderNumber: orderNumber,
		FromAddress: fromAddr,
		ToAddress:   toAddr,
		Status:      "requested",
	}
	if err := h.store.DB.Create(&order).Error; err != nil {
		return err
	}
	h.notifyOrderCreated(order, user, requestID, transcript, language, eta)
	return nil
}

func (h *Handler) notifyOrderCreated(order models.TaxiOrder, user *models.User, requestID, transcript, language, eta string) {
	if h.wsHub == nil {
		return
	}
	createdAt := order.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	payload := orderEvent{
		Event:      "order.created",
		Timestamp:  time.Now().UTC(),
		RequestID:  requestID,
		Transcript: strings.TrimSpace(transcript),
		Language:   strings.TrimSpace(language),
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
		Order: orderEventOrder{
			ID:          order.ID,
			OrderNumber: order.OrderNumber,
			FromAddress: order.FromAddress,
			ToAddress:   order.ToAddress,
			Status:      order.Status,
			ETA:         strings.TrimSpace(eta),
			CreatedAt:   createdAt,
		},
	}
	go h.wsHub.sendToUser(user.ID, payload)
}

func (h *Handler) notifyAssistantQuestion(user *models.User, requestID, transcript, language, action, message string) {
	if h.wsHub == nil || user == nil {
		return
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	payload := assistantQuestionEvent{
		Event:      "assistant.question",
		Timestamp:  time.Now().UTC(),
		RequestID:  strings.TrimSpace(requestID),
		Transcript: strings.TrimSpace(transcript),
		Language:   strings.TrimSpace(language),
		Action:     strings.TrimSpace(action),
		Message:    msg,
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
	}
	go h.wsHub.sendToUser(user.ID, payload)
}

func (h *Handler) notifyAssistantMessage(user *models.User, response map[string]any) {
	if h.wsHub == nil || user == nil || response == nil {
		return
	}
	payload := assistantMessageEvent{
		Event:      "assistant.message",
		Timestamp:  time.Now().UTC(),
		RequestID:  extractString(response["request_id"]),
		Transcript: extractString(response["transcript"]),
		Language:   extractString(response["language"]),
		Action:     extractString(response["action"]),
		Message:    extractString(response["message"]),
		Response:   response,
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
	}
	go h.wsHub.sendToUser(user.ID, payload)
}

func (h *Handler) notifyAssistantError(user *models.User, response map[string]any) {
	if h.wsHub == nil || user == nil || response == nil {
		return
	}
	msg := extractString(response["error"])
	if msg == "" {
		msg = "request failed"
	}
	payload := assistantErrorEvent{
		Event:     "assistant.error",
		Timestamp: time.Now().UTC(),
		Message:   msg,
		Response:  response,
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
	}
	go h.wsHub.sendToUser(user.ID, payload)
}

func (h *Handler) notifyChatReset(user *models.User) {
	if h.wsHub == nil || user == nil {
		return
	}
	payload := chatResetEvent{
		Event:     "chat.reset",
		Timestamp: time.Now().UTC(),
		Message:   "reset",
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
	}
	go h.wsHub.sendToUser(user.ID, payload)
}

func extractString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case []byte:
		return strings.TrimSpace(string(v))
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}
