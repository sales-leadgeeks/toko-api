package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

var nopLogger = zerolog.Nop()

// Task represents a job to be processed asynchronously.
type Task struct {
	Kind           string
	Payload        []byte
	IdempotencyKey string
	MaxAttempts    int
	Attempt        int
	Delay          time.Duration
}

// Enqueuer publishes tasks to Redis backed queues.
type Enqueuer struct {
	R           *redis.Client
	Prefix      string
	DedupTTL    time.Duration
	MaxAttempts int
}

// Enqueue inserts the task into the queue. If an idempotency key is supplied the
// task is only enqueued once within the configured deduplication window.
func (e Enqueuer) Enqueue(ctx context.Context, t Task) error {
	if e.R == nil {
		return errors.New("queue: redis client not configured")
	}
	kind := sanitizeKind(t.Kind)
	if kind == "" {
		return errors.New("queue: task kind is required")
	}
	msg := taskMessage{
		Kind:        kind,
		Key:         t.IdempotencyKey,
		Payload:     t.Payload,
		Attempt:     t.Attempt,
		MaxAttempts: t.MaxAttempts,
	}
	if msg.Attempt < 0 {
		msg.Attempt = 0
	}
	if msg.MaxAttempts <= 0 {
		if e.MaxAttempts > 0 {
			msg.MaxAttempts = e.MaxAttempts
		} else {
			msg.MaxAttempts = 10
		}
	}
	availableAt := time.Now().Add(t.Delay)
	msg.AvailableAt = availableAt.UnixNano()

	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	queueKey := e.queueKey(kind)
	score := float64(msg.AvailableAt)
	if msg.Key != "" {
		ttl := e.DedupTTL
		if ttl <= 0 {
			ttl = 24 * time.Hour
		}
		// The dedup check, the ZADD and the dedup SET run as one script, so the
		// dedup key can only exist when the task was actually queued. With a
		// separate SETNX a failed or cancelled ZADD would leave the key behind
		// and every retry inside the TTL would be silently dropped.
		_, err := enqueueDedupScript.Run(ctx, e.R,
			[]string{e.dedupKey(kind, msg.Key), queueKey},
			ttl.Milliseconds(), strconv.FormatFloat(score, 'f', -1, 64), string(raw),
		).Int()
		if err != nil {
			return err
		}
	} else if err := e.R.ZAdd(ctx, queueKey, redis.Z{Score: score, Member: raw}).Err(); err != nil {
		return err
	}
	if QueueDepth != nil {
		if depth, err := e.R.ZCard(ctx, queueKey).Result(); err == nil {
			QueueDepth.WithLabelValues(kind).Set(float64(depth))
		}
	}
	return nil
}

// enqueueDedupScript queues a task unless its dedup key exists. KEYS[1] is the
// dedup key, KEYS[2] the queue ZSET; ARGV is ttl (ms), score, member. ZADD runs
// before SET: if ZADD fails the script aborts and no dedup key is written.
// Returns 1 when queued, 0 when deduplicated.
var enqueueDedupScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
  return 0
end
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[3])
redis.call('SET', KEYS[1], '1', 'PX', ARGV[1])
return 1
`)

func (e Enqueuer) queueKey(kind string) string {
	if e.Prefix == "" {
		return fmt.Sprintf("queue:%s", kind)
	}
	return fmt.Sprintf("%s:queue:%s", e.Prefix, kind)
}

func (e Enqueuer) dedupKey(kind, key string) string {
	if e.Prefix == "" {
		return fmt.Sprintf("queue:dedup:%s:%s", kind, key)
	}
	return fmt.Sprintf("%s:dedup:%s:%s", e.Prefix, kind, key)
}

func sanitizeKind(kind string) string {
	for i := 0; i < len(kind); i++ {
		c := kind[i]
		if c >= 'a' && c <= 'z' {
			continue
		}
		if c >= '0' && c <= '9' {
			continue
		}
		if c == '-' || c == '_' || c == ':' {
			continue
		}
		return ""
	}
	return kind
}

// Worker consumes tasks for a specific kind.
type Worker struct {
	R                 *redis.Client
	Prefix            string
	Kind              string
	Concurrency       int
	VisibilityTimeout time.Duration
	Handler           func(context.Context, Task) error
	RetryBase         time.Duration
	RetryJitter       float64
	Store             Store
	HeartbeatInterval time.Duration
	// SoftDeadline bounds one run of the handler; it is shorter than the
	// visibility timeout.
	SoftDeadline time.Duration
	// ShutdownGrace is how long running tasks may finish after Run's context is
	// cancelled; the default is SoftDeadline, which lets every task finish.
	ShutdownGrace time.Duration
	Logger        *zerolog.Logger
	// DoneMarkerTTL, when positive, keeps a task's dedup key for this long
	// after a successful run instead of deleting it on ack, so re-enqueueing
	// the same idempotency key (e.g. the outbox relay re-dispatching an event
	// after another handler failed) is dropped rather than run again. Use at
	// least the relay's max age for kinds whose handlers are not idempotent
	// (email, push). Zero keeps the delete-on-ack behaviour.
	DoneMarkerTTL time.Duration
}

// Run processes tasks until ctx is cancelled. A task under way is kept in a
// processing set and becomes available again when its worker disappears, so
// every task runs at least once.
//
// After ctx is cancelled no new task is taken. Running tasks may finish within
// ShutdownGrace; what is still running then is cancelled and handed back to the
// queue without counting the attempt.
//
// A Redis failure does not end Run: it is logged and tried again.
func (w Worker) Run(ctx context.Context) error {
	if w.R == nil {
		return errors.New("queue: worker redis client not configured")
	}
	if w.Handler == nil {
		return errors.New("queue: worker handler not configured")
	}
	kind := sanitizeKind(w.Kind)
	if kind == "" {
		return errors.New("queue: worker kind is required")
	}
	visibility := w.VisibilityTimeout
	if visibility <= 0 {
		visibility = 30 * time.Second
	}
	heartbeat := w.HeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = 5 * time.Second
	}
	softDeadline := w.SoftDeadline
	if softDeadline <= 0 || softDeadline >= visibility {
		softDeadline = visibility - visibility/4
	}
	grace := w.ShutdownGrace
	if grace <= 0 {
		grace = softDeadline
	}

	logger := w.logger().With().Str("queue_kind", kind).Logger()
	processingKey, queueKey := w.processingKey(kind), w.queueKey(kind)
	// Tasks outlive ctx: running is cancelled only when the grace period ends.
	running, cancelRunning := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRunning()
	sem := make(chan struct{}, max(w.Concurrency, 1))
	var wg sync.WaitGroup

	requeueTicker := time.NewTicker(time.Second)
	defer requeueTicker.Stop()
	heartbeatTicker := time.NewTicker(heartbeat)
	defer heartbeatTicker.Stop()
	failures := 0
	redisFailed := func(err error, doing string) {
		if ctx.Err() != nil {
			return
		}
		failures++
		logger.Error().Err(err).Int("failures", failures).Msg(doing + " failed; trying again")
		pause(ctx, min(resilience.Backoff(retryPollBase, min(failures, 10), 0.2), retryPollMax))
	}

	for {
		select {
		case <-ctx.Done():
			logger.Info().Msg("worker shutdown initiated")
			if !waitFor(&wg, grace) {
				logger.Warn().Dur("grace", grace).Msg("tasks still running after the grace period are cancelled and handed back")
				cancelRunning()
				if !waitFor(&wg, bookkeepingTimeout) {
					logger.Warn().Msg("tasks ignored the cancellation; another worker repeats them after the visibility timeout")
				}
			}
			endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
			defer cancel()
			w.updateDepth(endCtx, queueKey, kind)
			w.updateDLQSize(endCtx, kind)
			return nil
		case <-requeueTicker.C:
			if err := w.requeueExpired(ctx, processingKey, queueKey); err != nil {
				redisFailed(err, "requeueing expired tasks")
				continue
			}
			w.updateDepth(ctx, queueKey, kind)
		case <-heartbeatTicker.C:
			w.updateDepth(ctx, queueKey, kind)
			w.updateDLQSize(ctx, kind)
		case sem <- struct{}{}:
			// The slot is taken before the task: a claimed task's visibility
			// timeout is already running.
			raw, err := w.claim(ctx, queueKey, processingKey, visibility)
			if err != nil {
				<-sem
				redisFailed(err, "taking a task")
				continue
			}
			failures = 0
			if raw == "" {
				<-sem
				pause(ctx, idlePoll)
				continue
			}
			wg.Add(1)
			go func() {
				defer func() { <-sem }()
				defer wg.Done()
				w.process(running, logger, queueKey, processingKey, raw, softDeadline)
			}()
		}
	}
}

const (
	// idlePoll is the wait between looks at an empty queue.
	idlePoll = 100 * time.Millisecond
	// retryPollBase and retryPollMax bound the wait after a Redis failure.
	retryPollBase = 200 * time.Millisecond
	retryPollMax  = 5 * time.Second
	// bookkeepingTimeout bounds recording a task's outcome.
	bookkeepingTimeout = 5 * time.Second
)

// claimScript moves the first due task from the queue (KEYS[1]) to the
// processing set (KEYS[2]) in one step, so it is never in neither. ARGV is the
// current time and the end of the visibility timeout.
var claimScript = redis.NewScript(`
local due = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, 1)
if not due[1] then
  return false
end
redis.call('ZREM', KEYS[1], due[1])
redis.call('ZADD', KEYS[2], ARGV[2], due[1])
return due[1]
`)

// returnScript moves a task from the processing set (KEYS[1]) back to the queue
// (KEYS[2]). ARGV is the claimed member, the new score and the new member. A
// task that is no longer in the processing set was already returned or
// finished, and nothing is added.
var returnScript = redis.NewScript(`
if redis.call('ZREM', KEYS[1], ARGV[1]) == 0 then
  return 0
end
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[3])
return 1
`)

func (w Worker) claim(ctx context.Context, queueKey, processingKey string, visibility time.Duration) (string, error) {
	now := time.Now()
	raw, err := claimScript.Run(ctx, w.R, []string{queueKey, processingKey},
		formatScore(now), formatScore(now.Add(visibility))).Text()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return raw, err
}

func (w Worker) giveBack(ctx context.Context, processingKey, queueKey, raw string, msg taskMessage) error {
	encoded, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return returnScript.Run(ctx, w.R, []string{processingKey, queueKey},
		raw, formatScore(time.Unix(0, msg.AvailableAt)), encoded).Err()
}

func formatScore(t time.Time) string {
	return strconv.FormatInt(t.UnixNano(), 10)
}

// process runs one claimed task and records its outcome. The outcome is
// recorded on a context of its own: a finished task must not run again because
// its deadline passed or the worker is stopping.
func (w Worker) process(running context.Context, logger zerolog.Logger, queueKey, processingKey, raw string, softDeadline time.Duration) {
	record := func(fn func(context.Context)) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(running), bookkeepingTimeout)
		defer cancel()
		fn(ctx)
	}
	msg, err := decodeMessage(raw)
	if err != nil {
		logger.Error().Err(err).Msg("unreadable task dropped")
		record(func(ctx context.Context) { _ = w.R.ZRem(ctx, processingKey, raw).Err() })
		return
	}
	claimed := msg
	msg.Attempt++

	jobCtx, cancel := context.WithTimeout(running, softDeadline)
	defer cancel()
	err = w.Handler(jobCtx, Task{Kind: msg.Kind, Payload: msg.Payload, IdempotencyKey: msg.Key, MaxAttempts: msg.MaxAttempts, Attempt: msg.Attempt})
	switch {
	case err == nil:
		record(func(ctx context.Context) { w.ack(ctx, processingKey, raw, msg) })
	case running.Err() != nil:
		// Cut off by the shutdown: the next worker repeats the same attempt.
		record(func(ctx context.Context) {
			claimed.AvailableAt = time.Now().UnixNano()
			if err := w.giveBack(ctx, processingKey, queueKey, raw, claimed); err != nil {
				logger.Error().Err(err).Msg("handing back a task failed; it runs again after the visibility timeout")
			}
		})
	default:
		logger.Warn().Err(err).Str("status", "retry").Int("attempt", msg.Attempt).Msg("job failed")
		record(func(ctx context.Context) { w.handleFailure(ctx, queueKey, processingKey, raw, msg, err) })
	}
}

// pause waits for d or until ctx is done.
func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// waitFor reports whether wg finished within d.
func waitFor(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// handleFailure queues the next attempt, or dead-letters the task after its
// last one. A task whose dead letter could not be stored stays in the queue.
func (w Worker) handleFailure(ctx context.Context, queueKey, processingKey, raw string, msg taskMessage, cause error) {
	msg.LastError = cause.Error()
	exhausted := msg.MaxAttempts > 0 && msg.Attempt >= msg.MaxAttempts
	if exhausted && w.pushToDLQ(ctx, msg) {
		_ = w.R.ZRem(ctx, processingKey, raw).Err()
		if msg.Key != "" {
			_ = w.R.Del(ctx, w.dedupKey(msg.Kind, msg.Key)).Err()
		}
		w.countProcessed(msg.Kind, "dlq")
		w.updateDLQSize(ctx, msg.Kind)
		return
	}
	base := w.RetryBase
	if base <= 0 {
		base = 200 * time.Millisecond
	}
	msg.AvailableAt = time.Now().Add(resilience.Backoff(base, msg.Attempt, w.RetryJitter)).UnixNano()
	if err := w.giveBack(ctx, processingKey, queueKey, raw, msg); err != nil {
		w.logger().Error().Err(err).Str("queue_kind", msg.Kind).Msg("queueing the next attempt failed; the task runs again after the visibility timeout")
	}
	w.countProcessed(msg.Kind, "retry")
	w.updateDepth(ctx, queueKey, msg.Kind)
}

func (w Worker) ack(ctx context.Context, processingKey, raw string, msg taskMessage) {
	_, err := w.R.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.ZRem(ctx, processingKey, raw)
		switch {
		case msg.Key == "":
		case w.DoneMarkerTTL > 0:
			p.Set(ctx, w.dedupKey(msg.Kind, msg.Key), "done", w.DoneMarkerTTL)
		default:
			p.Del(ctx, w.dedupKey(msg.Kind, msg.Key))
		}
		return nil
	})
	if err != nil {
		w.logger().Error().Err(err).Str("queue_kind", msg.Kind).Msg("recording a finished task failed; it runs again after the visibility timeout")
	}
	w.countProcessed(msg.Kind, "success")
	w.updateDepth(ctx, w.queueKey(msg.Kind), msg.Kind)
}

func (w Worker) countProcessed(kind, status string) {
	if QueueProcessedTotal != nil {
		QueueProcessedTotal.WithLabelValues(queueLabel(kind), status).Inc()
	}
}

// requeueExpired returns the tasks whose worker did not finish them within the
// visibility timeout. Their attempt counts: a task that takes its worker down
// must not be repeated forever.
func (w Worker) requeueExpired(ctx context.Context, processingKey, queueKey string) error {
	due, err := w.R.ZRangeByScore(ctx, processingKey, &redis.ZRangeBy{Min: "-inf", Max: formatScore(time.Now())}).Result()
	if err != nil {
		return err
	}
	for _, raw := range due {
		msg, err := decodeMessage(raw)
		if err != nil {
			_ = w.R.ZRem(ctx, processingKey, raw).Err()
			continue
		}
		msg.Attempt++
		msg.AvailableAt = time.Now().UnixNano()
		if err := w.giveBack(ctx, processingKey, queueKey, raw, msg); err != nil {
			return err
		}
	}
	return nil
}

func (w Worker) queueKey(kind string) string {
	if w.Prefix == "" {
		return fmt.Sprintf("queue:%s", kind)
	}
	return fmt.Sprintf("%s:queue:%s", w.Prefix, kind)
}

func (w Worker) processingKey(kind string) string {
	if w.Prefix == "" {
		return fmt.Sprintf("queue:%s:processing", kind)
	}
	return fmt.Sprintf("%s:%s:processing", w.Prefix, kind)
}

func (w Worker) dedupKey(kind, key string) string {
	if w.Prefix == "" {
		return fmt.Sprintf("queue:dedup:%s:%s", kind, key)
	}
	return fmt.Sprintf("%s:dedup:%s:%s", w.Prefix, kind, key)
}

func decodeMessage(raw string) (taskMessage, error) {
	var msg taskMessage
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return taskMessage{}, err
	}
	return msg, nil
}

func queueLabel(kind string) string {
	trimmed := strings.TrimSpace(kind)
	if trimmed == "" {
		return "default"
	}
	if sanitized := sanitizeKind(trimmed); sanitized != "" {
		return sanitized
	}
	return trimmed
}

func (w Worker) updateDepth(ctx context.Context, queueKey, kind string) {
	if QueueDepth == nil || w.R == nil {
		return
	}
	depth, err := w.R.ZCard(ctx, queueKey).Result()
	if err != nil {
		return
	}
	QueueDepth.WithLabelValues(queueLabel(kind)).Set(float64(depth))
}

func (w Worker) updateDLQSize(ctx context.Context, kind string) {
	if QueueDLQSize == nil || w.Store == nil {
		return
	}
	label := queueLabel(kind)
	count, err := w.Store.CountQueueDlq(ctx, label)
	if err != nil {
		return
	}
	QueueDLQSize.WithLabelValues(label).Set(float64(count))
}

// pushToDLQ stores the dead letter. It reports false when the task has to stay
// in the queue because the store failed; without a store there is nothing to wait
// for.
func (w Worker) pushToDLQ(ctx context.Context, msg taskMessage) bool {
	if w.Store == nil {
		return true
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return true
	}
	entry := DLQEntry{
		Kind:           msg.Kind,
		IdempotencyKey: msg.Key,
		Payload:        payload,
		Attempts:       msg.Attempt,
	}
	if msg.LastError != "" {
		entry.LastError = &msg.LastError
	}
	if _, err := w.Store.InsertQueueDlq(ctx, entry); err != nil && !errors.Is(err, ErrStoreUnavailable) {
		w.logger().Error().Err(err).Str("queue_kind", queueLabel(msg.Kind)).Msg("insert dlq entry failed")
		return false
	}
	return true
}

func (w Worker) logger() *zerolog.Logger {
	if w.Logger == nil {
		return &nopLogger
	}
	return w.Logger
}

type taskMessage struct {
	Kind        string `json:"kind"`
	Key         string `json:"key,omitempty"`
	Payload     []byte `json:"payload"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
	AvailableAt int64  `json:"available_at"`
	LastError   string `json:"last_error,omitempty"`
}
