package llm

import "context"

type AddressContext struct {
	Type      string
	Label     string
	Address   string
	IsDefault bool
}

type PendingState struct {
	Question        string
	MissingFields   []string
	Action          string
	FromAddress     string
	ToAddress       string
	AddressTypeFrom string
	AddressTypeTo   string
	Step            string
	FromLat         float64
	FromLng         float64
	ToLat           float64
	ToLng           float64
	Candidates      []Candidate
	CandidateFor    string
	FromQuery       string
	ToQuery         string
	ToCandidates    []Candidate
	PlaceType       string
	CustomLabel     string
	CustomRole      string
	ResumeStep      string
	ResumeQuestion  string
}

type Input struct {
	Transcript   string
	UserPhone    string
	Addresses    []AddressContext
	Pending      *PendingState
	History      []Message
	ForceNonTaxi bool
	Language     string
}

type IntentInput struct {
	Transcript string
	Addresses  []AddressContext
}

type IntentInterpretation struct {
	NormalizedText string `json:"normalized_text"`
	TaxiIntent     bool   `json:"taxi_intent"`
	HomeRole       string `json:"home_role"`
	CustomLabel    string `json:"custom_label"`
	PlaceType      string `json:"place_type"`
}

type Decision struct {
	Action          string
	Message         string
	FromAddress     string
	ToAddress       string
	AddressTypeFrom string
	AddressTypeTo   string
	SaveAddress     *SaveAddress
	MissingFields   []string
}

type SaveAddress struct {
	Type      string
	Label     string
	Address   string
	IsDefault bool
	Latitude  float64
	Longitude float64
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Candidate struct {
	Label     string
	Address   string
	Latitude  float64
	Longitude float64
}

type Client interface {
	Decide(ctx context.Context, input Input) (Decision, error)
	TransliterateAddress(ctx context.Context, input string) (string, error)
	NormalizeArmenian(ctx context.Context, input string) (string, error)
	InterpretIntent(ctx context.Context, input IntentInput) (IntentInterpretation, error)
}
