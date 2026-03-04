package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	authHeaderTimestamp = "X-Auth-Timestamp"
	authHeaderNonce     = "X-Auth-Nonce"
	authHeaderSignature = "X-Auth-Signature"
	authQueryTimestamp  = "auth_ts"
	authQueryNonce      = "auth_nonce"
	authQuerySignature  = "auth_sig"
	authPhoneKey        = "auth_phone"
)

var errAuthMissing = errors.New("missing auth headers")
var errAuthInvalid = errors.New("invalid auth")

func (h *Handler) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if strings.TrimSpace(h.cfg.AuthHMACSecret) == "" {
			c.Next()
			return
		}
		if c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		if isAuthExemptPath(c.Request.URL.Path) {
			c.Next()
			return
		}
		phone, err := h.verifyHMAC(c)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
			c.Abort()
			return
		}
		c.Set(authPhoneKey, phone)
		c.Next()
	}
}

func isAuthExemptPath(path string) bool {
	switch path {
	case "/", "/health", "/app", "/openapi.yaml", "/ws", "/api/ws", "/api/webhooks/xosum":
		return true
	default:
		return false
	}
}

func authPhoneFromContext(c *gin.Context) (string, bool) {
	if value, ok := c.Get(authPhoneKey); ok {
		if phone, ok := value.(string); ok && strings.TrimSpace(phone) != "" {
			return phone, true
		}
	}
	return "", false
}

func (h *Handler) requireAuthPhoneMatch(c *gin.Context, phone string) bool {
	authPhone, ok := authPhoneFromContext(c)
	if !ok {
		return true
	}
	if strings.TrimSpace(phone) == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "phone required"})
		return false
	}
	if authPhone != phone {
		c.JSON(http.StatusForbidden, gin.H{"error": "phone mismatch"})
		return false
	}
	return true
}

func (h *Handler) verifyHMAC(c *gin.Context) (string, error) {
	secret := strings.TrimSpace(h.cfg.AuthHMACSecret)
	if secret == "" {
		return "", errAuthMissing
	}
	isWS := isWebSocketPath(c.Request.URL.Path)
	phone := strings.TrimSpace(c.GetHeader("X-User-Phone"))
	queryPhone := strings.TrimSpace(c.Query("phone"))
	if phone == "" && isWS {
		phone = queryPhone
	} else if queryPhone != "" && queryPhone != phone {
		return "", errAuthInvalid
	}
	if phone == "" {
		return "", errAuthMissing
	}
	if pathPhone := strings.TrimSpace(c.Param("phone")); pathPhone != "" && pathPhone != phone {
		return "", errAuthInvalid
	}

	ts := strings.TrimSpace(c.GetHeader(authHeaderTimestamp))
	nonce := strings.TrimSpace(c.GetHeader(authHeaderNonce))
	signature := strings.TrimSpace(c.GetHeader(authHeaderSignature))
	if isWS {
		if ts == "" {
			ts = strings.TrimSpace(c.Query(authQueryTimestamp))
		}
		if nonce == "" {
			nonce = strings.TrimSpace(c.Query(authQueryNonce))
		}
		if signature == "" {
			signature = strings.TrimSpace(c.Query(authQuerySignature))
		}
	}
	if ts == "" || nonce == "" || signature == "" {
		return "", errAuthMissing
	}

	window := h.cfg.AuthHMACTimeWindow
	if window <= 0 {
		window = 5 * time.Minute
	}
	parsedTS, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "", errAuthInvalid
	}
	tsForCheck := parsedTS
	if len(ts) > 10 {
		tsForCheck = parsedTS / 1000
	}
	tsTime := time.Unix(tsForCheck, 0).UTC()
	now := time.Now().UTC()
	if tsTime.Before(now.Add(-window)) || tsTime.After(now.Add(window)) {
		return "", errAuthInvalid
	}

	if h.redis != nil {
		key := fmt.Sprintf("auth:nonce:%s:%s", phone, nonce)
		ok, redisErr := h.redis.SetNX(context.Background(), key, "1", window).Result()
		if redisErr != nil {
			return "", errAuthInvalid
		}
		if !ok {
			return "", errAuthInvalid
		}
	}

	payload := strings.Join([]string{
		phone,
		strings.ToUpper(c.Request.Method),
		c.Request.URL.Path,
		ts,
		nonce,
	}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(strings.ToLower(signature)), []byte(expected)) {
		return "", errAuthInvalid
	}
	return phone, nil
}

func isWebSocketPath(path string) bool {
	return path == "/ws" || path == "/api/ws"
}
