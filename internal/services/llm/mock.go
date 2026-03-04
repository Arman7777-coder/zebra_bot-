package llm

import "context"

type MockClient struct{}

func NewMockClient() *MockClient {
	return &MockClient{}
}

func (m *MockClient) Decide(_ context.Context, input Input) (Decision, error) {
	if input.Transcript == "" {
		return Decision{Action: "ask_clarification", Message: "Խնդրում եմ կրկնեք."}, nil
	}
	return Decision{Action: "ask_clarification", Message: "Խնդրում եմ ասեք ուր ենք գնում։"}, nil
}

func (m *MockClient) TransliterateAddress(_ context.Context, input string) (string, error) {
	return input, nil
}

func (m *MockClient) NormalizeArmenian(_ context.Context, input string) (string, error) {
	return input, nil
}

func (m *MockClient) InterpretIntent(_ context.Context, input IntentInput) (IntentInterpretation, error) {
	return IntentInterpretation{
		NormalizedText: input.Transcript,
		TaxiIntent:     false,
		HomeRole:       "",
		CustomLabel:    "",
		PlaceType:      "",
	}, nil
}
