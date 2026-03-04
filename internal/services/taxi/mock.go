package taxi

import (
	"context"
	"fmt"
	"time"

	"taxi-ai-backend/internal/services/ids"
)

type MockClient struct{}

func NewMockClient() *MockClient {
	return &MockClient{}
}

func (m *MockClient) CallTaxi(_ context.Context, _, _ string) (CallResult, error) {
	return CallResult{
		OrderNumber: fmt.Sprintf("MOCK-%s", ids.New()),
		ETA:         time.Now().Add(5 * time.Minute).Format(time.RFC3339),
	}, nil
}
