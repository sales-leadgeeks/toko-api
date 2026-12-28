package common

import (
	"context"
	"sync"

	"github.com/rs/zerolog"
)

// Background runs work that outlives the request that started it, such as
// sending mail. Shutdown waits for it. The zero value is ready to use.
type Background struct {
	Logger zerolog.Logger
	wg     sync.WaitGroup
}

// Go starts work. A panic is logged and ends only that work.
func (b *Background) Go(work func()) {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer func() {
			if p := recover(); p != nil {
				b.Logger.Error().Interface("panic", p).Msg("background work panicked")
			}
		}()
		work()
	}()
}

// Wait returns once all work has finished, or with ctx's error.
func (b *Background) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { b.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
