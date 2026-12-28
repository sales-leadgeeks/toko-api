package notify_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/lock"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/queue"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

// oneDeliveryStore keeps the state of one delivery the way Postgres does.
type oneDeliveryStore struct {
	notify.Store
	mu       sync.Mutex
	endpoint dbgen.WebhookEndpoint
	event    dbgen.DomainEvent
	row      dbgen.WebhookDelivery
}

func (s *oneDeliveryStore) with(fn func(*dbgen.WebhookDelivery)) dbgen.WebhookDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn != nil {
		fn(&s.row)
	}
	return s.row
}

func (s *oneDeliveryStore) GetWebhookEndpoint(context.Context, pgtype.UUID) (dbgen.WebhookEndpoint, error) {
	return s.endpoint, nil
}

func (s *oneDeliveryStore) GetDomainEvent(context.Context, pgtype.UUID) (dbgen.DomainEvent, error) {
	return s.event, nil
}

func (s *oneDeliveryStore) GetDeliveryByID(context.Context, pgtype.UUID) (dbgen.WebhookDelivery, error) {
	return s.with(nil), nil
}

func (s *oneDeliveryStore) MarkDelivering(context.Context, pgtype.UUID) error {
	s.with(func(d *dbgen.WebhookDelivery) { d.Status = dbgen.DeliveryStatusDELIVERING })
	return nil
}

func (s *oneDeliveryStore) MarkDelivered(_ context.Context, arg dbgen.MarkDeliveredParams) error {
	s.with(func(d *dbgen.WebhookDelivery) {
		d.Status, d.ResponseStatus, d.ResponseBody = dbgen.DeliveryStatusDELIVERED, arg.ResponseStatus, arg.ResponseBody
	})
	return nil
}

func (s *oneDeliveryStore) MarkFailedWithBackoff(_ context.Context, arg dbgen.MarkFailedWithBackoffParams) error {
	s.with(func(d *dbgen.WebhookDelivery) {
		d.Status = dbgen.DeliveryStatusFAILED
		d.Attempt++
		d.LastError = arg.LastError
		d.NextAttemptAt = pgtype.Timestamptz{Time: time.Now().Add(time.Duration(arg.DelaySec) * time.Second), Valid: true}
	})
	return nil
}

func (s *oneDeliveryStore) MoveToDLQ(context.Context, dbgen.MoveToDLQParams) error {
	s.with(func(d *dbgen.WebhookDelivery) { d.Status = dbgen.DeliveryStatusDLQ })
	return nil
}

func (s *oneDeliveryStore) InsertWebhookDlq(context.Context, dbgen.InsertWebhookDlqParams) (dbgen.WebhookDlq, error) {
	return dbgen.WebhookDlq{}, nil
}

func (s *oneDeliveryStore) ResetDeliveryForReplay(context.Context, pgtype.UUID) (dbgen.WebhookDelivery, error) {
	return s.with(func(d *dbgen.WebhookDelivery) {
		d.Status, d.Attempt = dbgen.DeliveryStatusPENDING, 0
		d.NextAttemptAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	}), nil
}

func (s *oneDeliveryStore) DeleteDlqByDelivery(context.Context, pgtype.UUID) error { return nil }

// deliveryRig runs the webhook-delivery queue worker against one endpoint.
func deliveryRig(t *testing.T, maxAttempt int32, endpoint http.HandlerFunc) (*oneDeliveryStore, *notify.Dispatcher, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	srv := httptest.NewServer(endpoint)
	t.Cleanup(srv.Close)

	store := &oneDeliveryStore{
		endpoint: dbgen.WebhookEndpoint{ID: toUUID(uuid.New()), Url: srv.URL, Secret: "s"},
		event:    dbgen.DomainEvent{ID: toUUID(uuid.New()), Topic: "order.paid", Payload: []byte(`{}`)},
	}
	store.row = dbgen.WebhookDelivery{ID: toUUID(uuid.New()), EndpointID: store.endpoint.ID, EventID: store.event.ID, Status: dbgen.DeliveryStatusPENDING, MaxAttempt: maxAttempt}
	dispatcher := &notify.Dispatcher{
		Store: store,
		HTTP: &resilience.HTTPClient{
			Client: srv.Client(), Breaker: resilience.NewBreaker(100, 1, time.Second), MaxAttempts: 1, Timeout: time.Second,
		},
		Queue:          queue.Enqueuer{R: client, Prefix: "wr", DedupTTL: time.Minute},
		BackoffBaseSec: 1,
		Enabled:        true,
		Replay:         notify.RedisReplayProtector{Client: client},
		ReplayTTL:      time.Minute,
	}
	handler := notify.DeliveryWorker{Dispatcher: dispatcher, Locker: lock.Locker{R: client}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = queue.Worker{
			R: client, Prefix: "wr", Kind: notify.WebhookDeliveryTask(), Concurrency: 2, VisibilityTimeout: 5 * time.Second,
			Handler: func(ctx context.Context, task queue.Task) error { return handler.Handle(ctx, task.Payload) },
		}.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return store, dispatcher, client
}

// taskFinished waits until the queue has let go of the delivery's task.
func taskFinished(t *testing.T, client *redis.Client, id string) {
	t.Helper()
	require.Eventually(t, func() bool {
		n, err := client.Exists(context.Background(), "wr:dedup:webhook-delivery:"+id).Result()
		return err == nil && n == 0
	}, 2*time.Second, 10*time.Millisecond)
}

func TestFailedDeliveryReachesTheEndpointAgain(t *testing.T) {
	var calls atomic.Int32
	store, dispatcher, client := deliveryRig(t, 5, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("thanks\x00\xff"))
	})
	require.NoError(t, dispatcher.EnqueueDelivery(context.Background(), uuidString(store.row.ID), 0, 5))

	require.Eventually(t, func() bool { return store.with(nil).Status == dbgen.DeliveryStatusDELIVERED }, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, int32(2), calls.Load(), "the retry is a real request")
	row := store.with(nil)
	require.Equal(t, int32(200), row.ResponseStatus.Int32)
	require.Equal(t, "thanks", row.ResponseBody.String)

	// An accepted event is not sent twice, even when a task is left over.
	store.with(func(d *dbgen.WebhookDelivery) {
		d.Status, d.NextAttemptAt = dbgen.DeliveryStatusPENDING, pgtype.Timestamptz{}
	})
	taskFinished(t, client, uuidString(row.ID))
	require.NoError(t, dispatcher.EnqueueDelivery(context.Background(), uuidString(row.ID), 0, 5))
	require.Eventually(t, func() bool { return store.with(nil).Status == dbgen.DeliveryStatusDELIVERED }, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, int32(2), calls.Load())
}

// Deleting an endpoint deletes its deliveries, but not their tasks.
func TestATaskOfADeletedEndpointIsDropped(t *testing.T) {
	_, dispatcher, client := deliveryRig(t, 1, func(http.ResponseWriter, *http.Request) { t.Error("nothing is sent") })
	dispatcher.Store = noDelivery{dispatcher.Store}
	require.NoError(t, notify.DeliveryWorker{Dispatcher: dispatcher, Locker: lock.Locker{R: client}}.Handle(context.Background(), []byte(uuid.NewString())))
}

type noDelivery struct{ notify.Store }

func (noDelivery) GetDeliveryByID(context.Context, pgtype.UUID) (dbgen.WebhookDelivery, error) {
	return dbgen.WebhookDelivery{}, pgx.ErrNoRows
}

func TestReplayedDeliveryIsQueued(t *testing.T) {
	var healthy atomic.Bool
	store, dispatcher, client := deliveryRig(t, 1, func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	id := uuidString(store.row.ID)
	require.NoError(t, dispatcher.EnqueueDelivery(context.Background(), id, 0, 1))
	require.Eventually(t, func() bool { return store.with(nil).Status == dbgen.DeliveryStatusDLQ }, 5*time.Second, 20*time.Millisecond)

	taskFinished(t, client, id)
	healthy.Store(true)
	r := chi.NewRouter()
	r.Post("/{id}/replay", (&notify.AdminHandler{Store: store, Disp: dispatcher}).ReplayDelivery)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/"+id+"/replay", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Eventually(t, func() bool { return store.with(nil).Status == dbgen.DeliveryStatusDELIVERED }, 5*time.Second, 20*time.Millisecond)
}
