package taxi

import "context"

type Client interface {
	CallTaxi(ctx context.Context, fromAddress, toAddress string) (CallResult, error)
}

type CallResult struct {
	OrderNumber string
	ETA         string
}
