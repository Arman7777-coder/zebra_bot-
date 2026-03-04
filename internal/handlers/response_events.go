package handlers

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
)

type responseCapture struct {
	gin.ResponseWriter
	body   *bytes.Buffer
	status int
}

func (r *responseCapture) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseCapture) Write(data []byte) (int, error) {
	if r.body != nil {
		r.body.Write(data)
	}
	return r.ResponseWriter.Write(data)
}

func (h *Handler) responseEventMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if path != "/api/text" && path != "/api/voice" {
			c.Next()
			return
		}

		capture := &responseCapture{
			ResponseWriter: c.Writer,
			body:           &bytes.Buffer{},
		}
		c.Writer = capture
		c.Next()

		status := capture.status
		if status == 0 {
			status = c.Writer.Status()
		}
		if status < 200 || status >= 300 {
			return
		}
		if !strings.Contains(c.Writer.Header().Get("Content-Type"), "application/json") {
			return
		}
		if capture.body == nil || capture.body.Len() == 0 {
			return
		}

		var resp struct {
			Action     string `json:"action"`
			Message    string `json:"message"`
			RequestID  string `json:"request_id"`
			Transcript string `json:"transcript"`
			Language   string `json:"language"`
		}
		if err := json.Unmarshal(capture.body.Bytes(), &resp); err != nil {
			return
		}
		if strings.TrimSpace(resp.Action) != "ask_clarification" {
			return
		}
		if strings.TrimSpace(resp.Message) == "" {
			return
		}

		phone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
		if phone == "" {
			if authPhone, ok := authPhoneFromContext(c); ok {
				phone = authPhone
			}
		}
		if phone == "" {
			return
		}
		user, err := h.getOrCreateUser(phone)
		if err != nil {
			return
		}
		h.notifyAssistantQuestion(user, resp.RequestID, resp.Transcript, resp.Language, resp.Action, resp.Message)
	}
}
