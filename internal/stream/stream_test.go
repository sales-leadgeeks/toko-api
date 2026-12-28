package stream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

type table struct {
	mu      sync.Mutex
	rows    map[pgtype.UUID]int
	fail    bool
	queries int
}

func (t *table) load(_ context.Context, ids []pgtype.UUID) (map[pgtype.UUID]int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.queries++
	if t.fail {
		return nil, errors.New("down")
	}
	out := map[pgtype.UUID]int{}
	for _, id := range ids {
		if v, ok := t.rows[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func (t *table) change(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f()
}

func newID() pgtype.UUID { return pgtype.UUID{Bytes: uuid.New(), Valid: true} }

func receive(t *testing.T, ch <-chan int) (int, bool) {
	t.Helper()
	select {
	case v, ok := <-ch:
		return v, ok
	case <-time.After(2 * time.Second):
		t.Fatal("no update")
		return 0, false
	}
}

func TestWatcher(t *testing.T) {
	a, b := newID(), newID()
	rows := &table{rows: map[pgtype.UUID]int{a: 1, b: 1}}
	w := &Watcher[int]{Load: rows.load, Interval: 5 * time.Millisecond}

	first, stopFirst := w.Watch(a, 1)
	second, stopSecond := w.Watch(a, 0) // has seen an older state
	other, stopOther := w.Watch(b, 1)
	got, _ := receive(t, second)
	require.Equal(t, 1, got)

	rows.change(func() { rows.rows[a] = 2; rows.fail = true })
	time.Sleep(20 * time.Millisecond)
	require.Empty(t, first)
	rows.change(func() { rows.fail = false })
	for _, ch := range []<-chan int{first, second} {
		got, _ := receive(t, ch)
		require.Equal(t, 2, got)
	}

	// A reader who is behind gets the newest state only.
	rows.change(func() { rows.rows[a] = 3 })
	time.Sleep(20 * time.Millisecond)
	rows.change(func() { rows.rows[a] = 4 })
	time.Sleep(20 * time.Millisecond)
	got, _ = receive(t, first)
	require.Equal(t, 4, got)
	require.Empty(t, first)
	require.Empty(t, other, "nothing changed there")

	rows.change(func() { delete(rows.rows, b) })
	_, ok := receive(t, other)
	require.False(t, ok, "the row is gone")

	stopFirst()
	stopSecond()
	stopOther()
	require.Eventually(t, func() bool { w.mu.Lock(); defer w.mu.Unlock(); return !w.polling }, 2*time.Second, time.Millisecond, "it stops without subscribers")

	// It starts again, once, however quickly people come and go.
	for range 50 {
		_, stop := w.Watch(a, 4)
		stop()
	}
	again, stop := w.Watch(a, 0)
	defer stop()
	got, _ = receive(t, again)
	require.Equal(t, 4, got)
	rows.change(func() { rows.queries = 0 })
	time.Sleep(100 * time.Millisecond)
	rows.change(func() { require.LessOrEqual(t, rows.queries, 25, "one poll runs") })
}

func TestGateCountsAnAddress(t *testing.T) {
	g := &Gate{PerUser: 5, PerAddress: 2, Total: 10}
	enter := func(user string) (func(), bool) {
		return g.Enter(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), "order", user)
	}
	leave, ok := enter("a")
	require.True(t, ok)
	_, ok = enter("b")
	require.True(t, ok)
	_, ok = enter("c")
	require.False(t, ok)
	leave()
	_, ok = enter("c")
	require.True(t, ok)
}

func TestGate(t *testing.T) {
	g := &Gate{PerUser: 2, Total: 3}
	enter := func(user string) (func(), int) {
		rec := httptest.NewRecorder()
		leave, ok := g.Enter(rec, httptest.NewRequest(http.MethodGet, "/", nil), "test", user)
		if ok {
			return leave, http.StatusOK
		}
		require.Contains(t, rec.Body.String(), "TOO_MANY_STREAMS")
		return nil, rec.Code
	}
	leave, _ := enter("a")
	_, code := enter("a")
	require.Equal(t, http.StatusOK, code)
	_, code = enter("a")
	require.Equal(t, http.StatusTooManyRequests, code)
	_, code = enter("b")
	require.Equal(t, http.StatusOK, code)
	_, code = enter("c")
	require.Equal(t, http.StatusTooManyRequests, code, "the process is full")
	leave()
	_, code = enter("c")
	require.Equal(t, http.StatusOK, code)
}

func TestFollow(t *testing.T) {
	rec := httptest.NewRecorder()
	s, err := Open(rec)
	require.NoError(t, err)
	updates := make(chan string, 3)
	updates <- "one\nline"
	updates <- "last"
	updates <- "never"
	Follow(t.Context(), s, updates, time.Minute, func(v string) (bool, error) {
		return v == "last", s.Send(map[bool]string{true: "7"}[v == "last"], "x.y", v)
	})
	require.Equal(t, "retry: 5000\n\nevent: x.y\ndata: \"one\\nline\"\n\nid: 7\nevent: x.y\ndata: \"last\"\n\n", rec.Body.String())
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))

	start := time.Now()
	Follow(t.Context(), s, make(chan string), 10*time.Millisecond, nil)
	require.Less(t, time.Since(start), time.Second, "it ends after its time")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	Follow(gone, s, make(chan string), time.Minute, nil)
}
