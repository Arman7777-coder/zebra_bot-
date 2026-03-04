package stt

import (
	"context"
	"errors"
)

type MockClient struct{}

func NewMockClient() *MockClient {
	return &MockClient{}
}

func (m *MockClient) Transcribe(_ context.Context, _ string) (string, error) {
	return "", errors.New("STT provider is not configured")
}
