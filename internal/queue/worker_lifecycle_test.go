package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/queue"
)

type rig struct {
	mr     *miniredis.Miniredis
	client *redis.Client
	enq    queue.Enqueuer
	stop   context.CancelFunc
	done   chan error
}

// startWorker runs w for kind "demo" and prefix "lc".
func startWorker(t *testing.T, w queue.Worker) *rig {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{mr: mr, client: client, enq: queue.Enqueuer{R: client, Prefix: "lc", DedupTTL: time.Minute, MaxAttempts: 3}, stop: cancel, done: make(chan error, 1)}
	w.R, w.Prefix, w.Kind = client, "lc", "demo"
	if w.VisibilityTimeout == 0 {
		w.VisibilityTimeout = 30 * time.Second
	}
	go func() { r.done <- w.Run(ctx) }()
	t.Cleanup(cancel)
	return r
}

func (r *rig) enqueue(t *testing.T, key string) {
	t.Helper()
	require.NoError(t, r.enq.Enqueue(context.Background(), queue.Task{Kind: "demo", Payload: []byte(key), IdempotencyKey: key}))
}

// members returns the attempts recorded on the tasks of a set.
func (r *rig) attempts(t *testing.T, key string) []int {
	t.Helper()
	raws, err := r.client.ZRange(context.Background(), key, 0, -1).Result()
	require.NoError(t, err)
	out := []int{}
	for _, raw := range raws {
		var msg struct {
			Attempt int `json:"attempt"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &msg))
		out = append(out, msg.Attempt)
	}
	return out
}

func waitDone(t *testing.T, r *rig, d time.Duration) {
	t.Helper()
	select {
	case err := <-r.done:
		require.NoError(t, err)
	case <-time.After(d):
		t.Fatalf("worker still running after %s", d)
	}
}

const (
	queueKey      = "lc:queue:demo"
	processingKey = "lc:demo:processing"
)

func TestShutdownLetsRunningTasksFinish(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var cancelled atomic.Bool
	r := startWorker(t, queue.Worker{
		Concurrency: 1, DoneMarkerTTL: time.Hour,
		Handler: func(ctx context.Context, _ queue.Task) error {
			close(entered)
			<-release
			cancelled.Store(ctx.Err() != nil)
			return nil
		},
	})
	r.enqueue(t, "a")
	<-entered
	r.enqueue(t, "b")
	r.stop()
	select {
	case <-r.done:
		t.Fatal("Run returned with a task under way")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	waitDone(t, r, 5*time.Second)

	require.False(t, cancelled.Load(), "the shutdown does not cancel the task")
	require.Empty(t, r.attempts(t, processingKey))
	require.Equal(t, []int{0}, r.attempts(t, queueKey), "the task that had not started waits for the next worker")
	marker, err := r.mr.Get("lc:dedup:demo:a")
	require.NoError(t, err)
	require.Equal(t, "done", marker, "the finished task is recorded and cannot run twice")
}

func TestShutdownHandsBackWhatExceedsTheGrace(t *testing.T) {
	entered := make(chan struct{})
	r := startWorker(t, queue.Worker{
		Concurrency: 1, ShutdownGrace: 50 * time.Millisecond,
		Handler: func(ctx context.Context, _ queue.Task) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	r.enqueue(t, "a")
	<-entered
	r.stop()
	waitDone(t, r, 5*time.Second)
	require.Empty(t, r.attempts(t, processingKey))
	require.Equal(t, []int{0}, r.attempts(t, queueKey), "an interrupted attempt does not count")

	// The next worker picks it up at once.
	var ran atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = queue.Worker{R: r.client, Prefix: "lc", Kind: "demo", Handler: func(_ context.Context, task queue.Task) error {
			ran.Store(int32(task.Attempt))
			return nil
		}}.Run(ctx)
	}()
	require.Eventually(t, func() bool { return ran.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
}

func TestShutdownIsBoundedWhenATaskIgnoresIt(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := startWorker(t, queue.Worker{
		ShutdownGrace: 20 * time.Millisecond,
		Handler:       func(context.Context, queue.Task) error { close(entered); <-release; return nil },
	})
	t.Cleanup(func() { close(release) })
	r.enqueue(t, "a")
	<-entered
	r.stop()
	waitDone(t, r, 10*time.Second)
	require.Equal(t, []int{0}, r.attempts(t, processingKey), "it stays claimed and runs again after the visibility timeout")
}

func TestWorkerSurvivesARedisOutage(t *testing.T) {
	var ran atomic.Int32
	r := startWorker(t, queue.Worker{Handler: func(context.Context, queue.Task) error { ran.Add(1); return nil }})
	r.enqueue(t, "a")
	require.Eventually(t, func() bool { return ran.Load() == 1 }, 2*time.Second, 10*time.Millisecond)

	r.mr.Close()
	time.Sleep(1500 * time.Millisecond)
	select {
	case err := <-r.done:
		t.Fatalf("Run returned %v during the outage", err)
	default:
	}
	require.NoError(t, r.mr.Restart())
	r.enqueue(t, "b")
	require.Eventually(t, func() bool { return ran.Load() == 2 }, 10*time.Second, 10*time.Millisecond)
	r.stop()
	waitDone(t, r, 5*time.Second)
}

func TestTaskOfALostWorkerRunsAgain(t *testing.T) {
	attempts := make(chan int, 4)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	r := startWorker(t, queue.Worker{
		Concurrency: 2, VisibilityTimeout: 200 * time.Millisecond,
		Handler: func(_ context.Context, task queue.Task) error {
			attempts <- task.Attempt
			if task.Attempt == 1 {
				<-block // the worker hangs
			}
			return nil
		},
	})
	r.enqueue(t, "a")
	require.Equal(t, 1, <-attempts)
	select {
	case n := <-attempts:
		require.Equal(t, 2, n)
	case <-time.After(5 * time.Second):
		t.Fatal("the task was not repeated")
	}
	require.Eventually(t, func() bool { return !r.mr.Exists(processingKey) && !r.mr.Exists(queueKey) }, 2*time.Second, 10*time.Millisecond)
}

type failingStore struct {
	*memoryStore
	failures atomic.Int32
}

func (s *failingStore) InsertQueueDlq(ctx context.Context, e queue.DLQEntry) (uuid.UUID, error) {
	if s.failures.Add(-1) >= 0 {
		return uuid.Nil, errors.New("database is away")
	}
	return s.memoryStore.InsertQueueDlq(ctx, e)
}

func TestTaskIsKeptUntilItsDeadLetterIsStored(t *testing.T) {
	store := &failingStore{memoryStore: newMemoryStore()}
	store.failures.Store(2)
	r := startWorker(t, queue.Worker{
		RetryBase: 5 * time.Millisecond, Store: store,
		Handler: func(context.Context, queue.Task) error { return errors.New("no") },
	})
	r.enqueue(t, "a")
	require.Eventually(t, func() bool { return len(store.snapshot()) == 1 }, 5*time.Second, 10*time.Millisecond)
	for _, entry := range store.snapshot() {
		require.Equal(t, 5, entry.Attempts, "three attempts and two while the store was away")
		require.Equal(t, "no", *entry.LastError)
	}
	require.Eventually(t, func() bool { return !r.mr.Exists("lc:dedup:demo:a") && !r.mr.Exists(queueKey) }, 2*time.Second, 10*time.Millisecond)
}

func TestUnreadableTaskIsDropped(t *testing.T) {
	var ran atomic.Int32
	r := startWorker(t, queue.Worker{Handler: func(context.Context, queue.Task) error { ran.Add(1); return nil }})
	_, err := r.mr.ZAdd(queueKey, 1, "not json")
	require.NoError(t, err)
	r.enqueue(t, "a")
	require.Eventually(t, func() bool { return ran.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return !r.mr.Exists(processingKey) }, 2*time.Second, 10*time.Millisecond)
}
