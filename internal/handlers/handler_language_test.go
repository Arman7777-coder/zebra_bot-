package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"taxi-ai-backend/internal/config"
	"taxi-ai-backend/internal/db"
	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/llm"
)

type fakeLLM struct {
	normalized string
}

func (f fakeLLM) Decide(ctx context.Context, input llm.Input) (llm.Decision, error) {
	return llm.Decision{Action: "reply_user", Message: "ok"}, nil
}

func (f fakeLLM) TransliterateAddress(ctx context.Context, input string) (string, error) {
	return "", nil
}

func (f fakeLLM) NormalizeArmenian(ctx context.Context, input string) (string, error) {
	return input, nil
}

func (f fakeLLM) InterpretIntent(ctx context.Context, input llm.IntentInput) (llm.IntentInterpretation, error) {
	return llm.IntentInterpretation{NormalizedText: f.normalized}, nil
}

type transcriptResponse struct {
	Message string `json:"message"`
	Action  string `json:"action"`
}

func decodeResponse(t *testing.T, rr *httptest.ResponseRecorder) transcriptResponse {
	t.Helper()
	var resp transcriptResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

func newTestHandler(t *testing.T, llmClient llm.Client) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dbConn, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := dbConn.AutoMigrate(&models.User{}, &models.Address{}, &models.TaxiOrder{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}

	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("start miniredis: %v", err)
	}
	redisClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})

	cfg := config.DefaultConfig()
	cfg.LLMOnly = false
	cfg.ConversationTTL = time.Minute
	cfg.RequestTimeout = time.Second

	h := New(cfg, &db.Store{DB: dbConn}, redisClient, nil, llmClient, nil, nil)
	t.Cleanup(func() {
		_ = redisClient.Close()
		mr.Close()
		sqlDB, err := dbConn.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})
	return h
}

func TestPendingDecisionKeepsTranscriptLanguage(t *testing.T) {
	handler := newTestHandler(t, fakeLLM{normalized: "փոխել տան հասցեն"})
	user := &models.User{ID: "user-1", Phone: "+37400000000"}

	pending := &llm.PendingState{
		Action:      "call_taxi",
		Step:        "confirm",
		Question:    "Confirm the taxi A to B?",
		FromAddress: "A",
		ToAddress:   "B",
	}
	handler.setConversationState(user.ID, pending)

	rr := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rr)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/text", nil)

	handler.handleTranscript(c, context.Background(), user, "change the home address", "req-1", RequestLocation{})

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}
	resp := decodeResponse(t, rr)
	if resp.Action != "ask_clarification" {
		t.Fatalf("unexpected action: %s", resp.Action)
	}
	want := pendingTaxiDecisionMessage("en")
	if resp.Message != want {
		t.Fatalf("unexpected message: %q", resp.Message)
	}
}

func TestNumericSelectionUsesPendingLanguage(t *testing.T) {
	handler := newTestHandler(t, fakeLLM{})
	user := &models.User{ID: "user-2", Phone: "+37400000001"}

	pending := &llm.PendingState{
		Action:       "call_taxi",
		Step:         "choose_location",
		Question:     "Выберите один из вариантов и скажите номер.",
		CandidateFor: "from",
		Candidates: []llm.Candidate{
			{Label: "Origin", Address: "From street 1"},
		},
		ToAddress: "To street 2",
	}
	handler.setConversationState(user.ID, pending)

	rr := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rr)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/text", nil)

	handler.handleTranscript(c, context.Background(), user, "1", "req-2", RequestLocation{})

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}
	resp := decodeResponse(t, rr)
	if resp.Action != "ask_clarification" {
		t.Fatalf("unexpected action: %s", resp.Action)
	}
	if !strings.HasPrefix(resp.Message, "Подтвердить такси") {
		t.Fatalf("unexpected message: %q", resp.Message)
	}
}
