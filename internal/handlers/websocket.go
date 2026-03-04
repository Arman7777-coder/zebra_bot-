package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/ids"
)

const (
	wsReadLimit  = 64 * 1024
	wsPongWait   = 60 * time.Second
	wsPingPeriod = 30 * time.Second
	wsPingWait   = 10 * time.Second
)

type wsClient struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (c *wsClient) writeJSON(payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.WriteMessage(websocket.TextMessage, data)
}

func (c *wsClient) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn.Close()
}

func (c *wsClient) ping() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(wsPingWait))
}

type wsHub struct {
	mu      sync.RWMutex
	clients map[string]map[*wsClient]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{
		clients: make(map[string]map[*wsClient]struct{}),
	}
}

func (h *wsHub) register(userID string, conn *websocket.Conn) *wsClient {
	client := &wsClient{conn: conn}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[userID] == nil {
		h.clients[userID] = make(map[*wsClient]struct{})
	}
	h.clients[userID][client] = struct{}{}
	return client
}

func (h *wsHub) unregister(userID string, client *wsClient) {
	if client == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[userID] != nil {
		delete(h.clients[userID], client)
		if len(h.clients[userID]) == 0 {
			delete(h.clients, userID)
		}
	}
}

func (h *wsHub) sendToUser(userID string, payload any) {
	if h == nil {
		return
	}
	h.mu.RLock()
	clients := make([]*wsClient, 0, len(h.clients[userID]))
	for client := range h.clients[userID] {
		clients = append(clients, client)
	}
	h.mu.RUnlock()
	for _, client := range clients {
		if err := client.writeJSON(payload); err != nil {
			log.Printf("ws: write failed: %v", err)
			client.close()
			h.unregister(userID, client)
		}
	}
}

type wsConnectedEvent struct {
	Event     string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	User      orderEventUser `json:"user"`
}

func (h *Handler) wsHandler(c *gin.Context) {
	phone, ok := authPhoneFromContext(c)
	if !ok {
		phone = strings.TrimSpace(c.Query("phone"))
		if phone == "" {
			phone = strings.TrimSpace(c.GetHeader("X-User-Phone"))
		}
	}
	if phone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "phone required"})
		return
	}
	user, err := h.getOrCreateUser(phone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}
	allowedOrigins := parseAllowedOrigins(h.cfg.WSAllowedOrigins)
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			return isOriginAllowed(r.Header.Get("Origin"), allowedOrigins)
		},
	}
	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("ws: upgrade failed: %v", err)
		return
	}
	conn.SetReadLimit(wsReadLimit)
	conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(wsPongWait))
		return nil
	})

	client := h.wsHub.register(user.ID, conn)
	if err := client.writeJSON(wsConnectedEvent{
		Event:     "connected",
		Timestamp: time.Now().UTC(),
		User: orderEventUser{
			ID:    user.ID,
			Phone: user.Phone,
		},
	}); err != nil {
		h.wsHub.unregister(user.ID, client)
		client.close()
		return
	}

	done := make(chan struct{})
	var closeOnce sync.Once
	signalDone := func() {
		closeOnce.Do(func() {
			close(done)
		})
	}
	go func() {
		ticker := time.NewTicker(wsPingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := client.ping(); err != nil {
					signalDone()
					return
				}
			case <-done:
				return
			}
		}
	}()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		h.handleWSMessage(user, data)
	}
	signalDone()
	h.wsHub.unregister(user.ID, client)
	client.close()
}

type wsInboundMessage struct {
	Event     string   `json:"event"`
	Text      string   `json:"text"`
	Lat       *float64 `json:"lat"`
	Lng       *float64 `json:"lng"`
	RequestID string   `json:"request_id"`
}

func (h *Handler) handleWSMessage(user *models.User, data []byte) {
	if user == nil {
		return
	}
	event := ""
	text := ""
	var payload wsInboundMessage
	if err := json.Unmarshal(data, &payload); err == nil {
		event = strings.ToLower(strings.TrimSpace(payload.Event))
		text = strings.TrimSpace(payload.Text)
	} else {
		var rawText string
		if err := json.Unmarshal(data, &rawText); err == nil {
			text = strings.TrimSpace(rawText)
		} else {
			text = strings.TrimSpace(string(data))
		}
	}

	switch event {
	case "client.reset", "reset":
		h.startNewSession(user.ID)
		h.notifyChatReset(user)
		return
	case "client.ping", "ping":
		h.wsHub.sendToUser(user.ID, map[string]any{
			"event":     "pong",
			"timestamp": time.Now().UTC(),
		})
		return
	}

	if event != "" && event != "client.message" && event != "message" {
		return
	}
	if text == "" {
		return
	}

	requestID := strings.TrimSpace(payload.RequestID)
	if requestID == "" {
		requestID = ids.New()
	}
	location := RequestLocation{}
	if payload.Lat != nil && payload.Lng != nil {
		location = RequestLocation{Lat: *payload.Lat, Lng: *payload.Lng, Provided: true}
	}
	response, err := h.handleTranscriptWS(user, text, requestID, location)
	if err != nil {
		h.notifyAssistantError(user, map[string]any{"error": err.Error()})
		return
	}
	if response == nil {
		return
	}
	if _, ok := response["error"]; ok {
		h.notifyAssistantError(user, response)
		return
	}
	h.notifyAssistantMessage(user, response)
}

func (h *Handler) handleTranscriptWS(user *models.User, transcript, requestID string, location RequestLocation) (map[string]any, error) {
	if strings.TrimSpace(transcript) == "" {
		return nil, errors.New("empty message")
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	ctx, cancel := context.WithTimeout(context.Background(), h.cfg.RequestTimeout)
	defer cancel()
	h.handleTranscript(c, ctx, user, transcript, requestID, location)
	if recorder.Body == nil || recorder.Body.Len() == 0 {
		return nil, errors.New("empty response")
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		return nil, err
	}
	return response, nil
}

func parseAllowedOrigins(raw string) map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, item := range strings.Split(raw, ",") {
		value := strings.TrimSpace(item)
		if value != "" {
			allowed[value] = struct{}{}
		}
	}
	return allowed
}

func isOriginAllowed(origin string, allowed map[string]struct{}) bool {
	if len(allowed) == 0 || origin == "" {
		return true
	}
	_, ok := allowed[origin]
	return ok
}
