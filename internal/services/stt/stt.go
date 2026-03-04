package stt

import (
	"context"
	"errors"
	"fmt"
)

type Client interface {
	Transcribe(ctx context.Context, audioPath string) (string, error)
}

type Provider string

const (
	ProviderGoogle     Provider = "google"
	ProviderElevenLabs Provider = "elevenlabs"
	ProviderWav        Provider = "wav"
	ProviderXosum      Provider = "xosum"
	ProviderMock       Provider = "mock"
	ProviderMulti      Provider = "multi"
)

type AsyncError struct {
	DocID string
}

func (e *AsyncError) Error() string {
	if e.DocID == "" {
		return "transcription pending"
	}
	return fmt.Sprintf("transcription pending: %s", e.DocID)
}

func AsAsyncError(err error) (*AsyncError, bool) {
	if err == nil {
		return nil, false
	}
	var async *AsyncError
	if errors.As(err, &async) {
		return async, true
	}
	return nil, false
}
