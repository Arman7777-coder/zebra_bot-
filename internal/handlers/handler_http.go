package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/ids"
	"taxi-ai-backend/internal/services/llm"
	"taxi-ai-backend/internal/services/stt"

	"github.com/gin-gonic/gin"
)

func (h *Handler) homeHandler(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Taxi AI API Docs</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
  <style>
    body { margin: 0; background: #f6f6f6; }
    .swagger-ui .topbar { display: none; }
  </style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    window.onload = function () {
      SwaggerUIBundle({
        url: "/openapi.yaml",
        dom_id: "#swagger-ui",
        deepLinking: true,
        persistAuthorization: true
      });
    };
  </script>
</body>
</html>`)
}

func (h *Handler) healthHandler(c *gin.Context) {
	var count int64
	dbError := h.store.DB.Model(&models.User{}).Count(&count).Error
	redisError := h.redis.Ping(c.Request.Context()).Err()

	status := "healthy"
	if dbError != nil || redisError != nil {
		status = "degraded"
	}

	c.JSON(http.StatusOK, gin.H{
		"status":      status,
		"timestamp":   time.Now().Format(time.RFC3339),
		"database_ok": dbError == nil,
		"redis_ok":    redisError == nil,
		"users_count": count,
	})
}

func (h *Handler) voiceHandler(c *gin.Context) {
	userPhone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
	if userPhone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "X-User-Phone header required"})
		return
	}

	file, err := c.FormFile("voice")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "voice file required"})
		return
	}

	if err := os.MkdirAll(h.cfg.AudioDir, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to prepare storage"})
		return
	}

	user, err := h.getOrCreateUser(userPhone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}

	requestID := ids.New()
	audioPath := filepath.Join(h.cfg.AudioDir, fmt.Sprintf("%s-%s", requestID, filepath.Base(file.Filename)))

	if err := c.SaveUploadedFile(file, audioPath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save audio"})
		return
	}

	location := parseLocationFromForm(c)

	ctx, cancel := context.WithTimeout(c.Request.Context(), h.cfg.RequestTimeout)
	defer cancel()

	transcript, err := h.stt.Transcribe(ctx, audioPath)
	if err != nil {
		if asyncErr, ok := stt.AsAsyncError(err); ok {
			h.storeXosumJob(user.ID, user.Phone, requestID, asyncErr.DocID, location)
			c.JSON(http.StatusAccepted, gin.H{
				"status":     "processing",
				"request_id": requestID,
				"doc_id":     asyncErr.DocID,
				"message":    "Վերծանումը սկսված է։",
			})
			return
		}
		log.Printf("STT error: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to transcribe audio"})
		return
	}

	h.handleTranscript(c, ctx, user, transcript, requestID, location)
	return
}

type textRequest struct {
	Text string   `json:"text"`
	Lat  *float64 `json:"lat"`
	Lng  *float64 `json:"lng"`
}

type xosumWebhookPayload struct {
	EventType     string          `json:"event_type"`
	Secret        string          `json:"secret"`
	DocID         string          `json:"docId"`
	Transcription string          `json:"transcription"`
	Metadata      json.RawMessage `json:"metadata"`
}

func (h *Handler) textHandler(c *gin.Context) {
	userPhone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
	if userPhone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "X-User-Phone header required"})
		return
	}

	var req textRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	transcript := strings.TrimSpace(req.Text)
	if transcript == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "text is required"})
		return
	}
	location := RequestLocation{}
	if req.Lat != nil && req.Lng != nil {
		location = RequestLocation{Lat: *req.Lat, Lng: *req.Lng, Provided: true}
	}

	user, err := h.getOrCreateUser(userPhone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), h.cfg.RequestTimeout)
	defer cancel()

	requestID := ids.New()
	h.handleTranscript(c, ctx, user, transcript, requestID, location)
}

func (h *Handler) resetHandler(c *gin.Context) {
	userPhone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
	if userPhone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "X-User-Phone header required"})
		return
	}
	user, err := h.getOrCreateUser(userPhone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}
	h.startNewSession(user.ID)
	c.JSON(http.StatusOK, gin.H{"status": "reset"})
}

func (h *Handler) debugHandler(c *gin.Context) {
	phone := strings.TrimSpace(c.Param("phone"))
	if phone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "phone required"})
		return
	}
	if !h.requireAuthPhoneMatch(c, phone) {
		return
	}
	user, err := h.getOrCreateUser(phone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}
	pending, _ := h.getConversationState(user.ID)
	debug := buildDebugLine(pending)
	lastDebug := h.getDebug(user.ID)
	if lastDebug != "" {
		debug = lastDebug + " | " + debug
	}
	c.JSON(http.StatusOK, gin.H{
		"debug": debug,
	})
}

func (h *Handler) xosumWebhookHandler(c *gin.Context) {
	var payload xosumWebhookPayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		return
	}
	if payload.EventType != "transcript_ready" {
		c.JSON(http.StatusOK, gin.H{"status": "ignored"})
		return
	}
	if h.cfg.XosumWebhookSecret != "" && payload.Secret != h.cfg.XosumWebhookSecret {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid secret"})
		return
	}
	if payload.DocID == "" || strings.TrimSpace(payload.Transcription) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing docId or transcription"})
		return
	}
	h.storeXosumTranscript(payload.DocID, payload.Transcription)
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handler) transcriptionStatusHandler(c *gin.Context) {
	docID := strings.TrimSpace(c.Param("docId"))
	if docID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "docId required"})
		return
	}
	userPhone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
	if userPhone == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "X-User-Phone header required"})
		return
	}
	job, ok := h.getXosumJob(docID)
	if !ok || job.Phone != userPhone {
		c.JSON(http.StatusNotFound, gin.H{"error": "job not found"})
		return
	}
	transcript, ok := h.getXosumTranscript(docID)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"status": "processing"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":     "ready",
		"doc_id":     docID,
		"transcript": transcript,
		"lat":        job.Lat,
		"lng":        job.Lng,
	})
}

func (h *Handler) addressHandler(c *gin.Context) {
	var request struct {
		Phone   string `json:"phone" binding:"required"`
		Type    string `json:"type" binding:"required"`
		Address string `json:"address" binding:"required"`
		Label   string `json:"label"`
		Default bool   `json:"is_default"`
	}

	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !h.requireAuthPhoneMatch(c, request.Phone) {
		return
	}

	user, err := h.getOrCreateUser(request.Phone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}

	address, lat, lng, candidates, err := h.normalizeLocation(c.Request.Context(), request.Address, 0, 0, false, false)
	if errors.Is(err, errAmbiguousLocation) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ambiguous address"})
		return
	}
	if err != nil {
		if errors.Is(err, errOutsideServiceArea) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "address must be in Yerevan"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid address"})
		return
	}
	if len(candidates) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ambiguous address"})
		return
	}
	err = h.saveAddress(user.ID, llm.SaveAddress{
		Type:      request.Type,
		Label:     request.Label,
		Address:   address,
		IsDefault: request.Default,
		Latitude:  lat,
		Longitude: lng,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Address saved successfully",
	})
}

func (h *Handler) getUserHandler(c *gin.Context) {
	phone := c.Param("phone")
	if !h.requireAuthPhoneMatch(c, phone) {
		return
	}

	var user models.User
	if err := h.store.DB.Where("phone = ?", phone).First(&user).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	var addresses []models.Address
	h.store.DB.Where("user_id = ?", user.ID).Find(&addresses)

	c.JSON(http.StatusOK, gin.H{
		"user":      user,
		"addresses": addresses,
		"count":     len(addresses),
	})
}

func (h *Handler) seedHandler(c *gin.Context) {
	var request struct {
		Phone     string `json:"phone"`
		Addresses []struct {
			Type      string `json:"type"`
			Label     string `json:"label"`
			Address   string `json:"address"`
			IsDefault bool   `json:"is_default"`
		} `json:"addresses"`
	}

	if err := c.ShouldBindJSON(&request); err != nil && err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	phone := strings.TrimSpace(request.Phone)
	if authPhone, ok := authPhoneFromContext(c); ok {
		if phone == "" {
			phone = authPhone
		} else if phone != authPhone {
			c.JSON(http.StatusForbidden, gin.H{"error": "phone mismatch"})
			return
		}
	}
	if phone == "" {
		phone = generateTestPhone()
	}

	user, err := h.getOrCreateUser(phone)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get user"})
		return
	}

	if len(request.Addresses) == 0 {
		request.Addresses = []struct {
			Type      string `json:"type"`
			Label     string `json:"label"`
			Address   string `json:"address"`
			IsDefault bool   `json:"is_default"`
		}{
			{Type: "home", Label: "home", Address: "Test Home Address", IsDefault: true},
			{Type: "work", Label: "work", Address: "Test Work Address", IsDefault: false},
		}
	}

	for _, addr := range request.Addresses {
		err = h.saveAddress(user.ID, llm.SaveAddress{
			Type:      addr.Type,
			Label:     addr.Label,
			Address:   addr.Address,
			IsDefault: addr.IsDefault,
		})
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"status": "success",
		"user":   user,
	})
}
