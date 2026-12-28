package common

import "context"

type turnKey struct{}

// WithTurn keeps how a request gives back its turn among the requests of its address.
func WithTurn(ctx context.Context, leave func()) context.Context {
	return context.WithValue(ctx, turnKey{}, leave)
}

// LeaveTurn gives the turn back, before a request waits for another service: the others of
// its address would wait with it. These requests have limits of their own.
func LeaveTurn(ctx context.Context) {
	if leave, ok := ctx.Value(turnKey{}).(func()); ok {
		leave()
	}
}
