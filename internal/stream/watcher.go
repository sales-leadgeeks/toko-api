// Package stream sends server-sent events. A Watcher notices changes with one
// query per interval for everything that is watched, so the cost does not grow
// with the number of streams and no writer has to announce anything.
package stream

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"
)

// loadTimeout bounds one query of a Watcher.
const loadTimeout = 5 * time.Second

// Watcher tells its subscribers when the state of a row changes. The zero value
// with Load and Interval is ready to use.
type Watcher[T comparable] struct {
	// Load returns the current state of the rows that exist.
	Load     func(context.Context, []pgtype.UUID) (map[pgtype.UUID]T, error)
	Interval time.Duration
	Logger   zerolog.Logger

	mu      sync.Mutex
	subs    map[*subscription[T]]struct{}
	polling bool
}

type subscription[T comparable] struct {
	id      pgtype.UUID
	last    T
	updates chan T // holds the newest state only
}

// Watch reports every state of the row that differs from the last one, starting
// from the state the caller has seen. The channel is closed when the row is gone.
// stop must be called.
func (w *Watcher[T]) Watch(id pgtype.UUID, seen T) (updates <-chan T, stop func()) {
	sub := &subscription[T]{id: id, last: seen, updates: make(chan T, 1)}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.subs == nil {
		w.subs = map[*subscription[T]]struct{}{}
	}
	w.subs[sub] = struct{}{}
	if !w.polling {
		w.polling = true
		go w.poll()
	}
	return sub.updates, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.subs, sub)
	}
}

// poll runs while there are subscribers.
func (w *Watcher[T]) poll() {
	ticker := time.NewTicker(w.Interval)
	defer ticker.Stop()
	for range ticker.C {
		ids, ok := w.watched()
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		states, err := w.Load(ctx, ids)
		cancel()
		if err != nil {
			w.Logger.Warn().Err(err).Msg("event stream: state not loaded, trying again")
			continue
		}
		w.publish(ids, states)
	}
}

// watched returns the ids to load. ok is false when nobody watches any more; the
// next Watch then starts a new poll.
func (w *Watcher[T]) watched() (ids []pgtype.UUID, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := map[pgtype.UUID]bool{}
	for sub := range w.subs {
		if !seen[sub.id] {
			seen[sub.id] = true
			ids = append(ids, sub.id)
		}
	}
	w.polling = len(ids) > 0
	return ids, w.polling
}

func (w *Watcher[T]) publish(ids []pgtype.UUID, states map[pgtype.UUID]T) {
	loaded := map[pgtype.UUID]bool{}
	for _, id := range ids {
		loaded[id] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for sub := range w.subs {
		state, found := states[sub.id]
		switch {
		case !loaded[sub.id]: // subscribed while the query ran
		case !found:
			close(sub.updates)
			delete(w.subs, sub)
		case state != sub.last:
			sub.last = state
			select {
			case <-sub.updates: // a slow reader gets the newest state
			default:
			}
			sub.updates <- state
		}
	}
}
