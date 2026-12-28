package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/jobs"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/queue"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/proc"
)

func TestMain(m *testing.M) { proc.Main(m, main) }

type workerProcess struct {
	*proc.Process
	prefix, metrics string
	redis           *redis.Client
	db              *pgfixture.DB
}

// startWorker runs the worker as its own process on the test's database and
// Redis, with a queue prefix of its own.
func startWorker(t *testing.T, env map[string]string) *workerProcess {
	t.Helper()
	db := pgfixture.Open(t)
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		t.Skip("REDIS_URL not set; skipping the process test")
	}
	opts, err := redis.ParseURL(redisURL)
	require.NoError(t, err)
	client := redis.NewClient(opts)
	p := &workerProcess{prefix: "process-" + pgfixture.RandSuffix(), metrics: "127.0.0.1:" + proc.FreePort(t), redis: client, db: db}
	t.Cleanup(func() {
		ctx := context.Background()
		for iter := client.Scan(ctx, 0, p.prefix+":*", 100).Iterator(); iter.Next(ctx); {
			client.Del(ctx, iter.Val())
		}
		_ = client.Close()
	})
	all := map[string]string{
		"APP_ENV": "development", "DATABASE_URL": db.URL, "JWT_SECRET": "process",
		"QUEUE_REDIS_PREFIX": p.prefix, "WORKER_METRICS_ADDR": p.metrics,
	}
	for k, v := range env {
		all[k] = v
	}
	p.Process = proc.Start(t, all)
	return p
}

// relay is an SMTP server that holds its answer to a message until released.
type relay struct {
	port     string
	received chan string
	release  chan struct{}
}

func newRelay(t *testing.T) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	r := &relay{port: port, received: make(chan string, 4), release: make(chan struct{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go r.talk(conn)
		}
	}()
	return r
}

func (r *relay) talk(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	in := bufio.NewReader(conn)
	say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
	say("220 relay")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
		case strings.HasPrefix(cmd, "DATA"):
			say("354 go on")
			var msg strings.Builder
			for line, _ = in.ReadString('\n'); line != ".\r\n" && line != ""; line, _ = in.ReadString('\n') {
				msg.WriteString(line)
			}
			r.received <- msg.String()
			<-r.release
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// After SIGTERM the real worker finishes the email it is sending, records it as
// done, leaves the rest in the queue and exits 0.
func TestWorkerProcessFinishesTheTaskUnderWay(t *testing.T) {
	smtp := newRelay(t)
	w := startWorker(t, map[string]string{
		"SMTP_HOST": "127.0.0.1", "SMTP_PORT": smtp.port, "NOTIFY_FROM_EMAIL": "shop@example.test",
		"QUEUE_CONCURRENCY_EMAIL": "1", "WORKER_JOBS_ENABLED": "true",
	})
	ctx := context.Background()
	var event string
	store := w.db.Tenant()
	buyer, _ := w.db.User()
	order := w.db.Order(pgfixture.OrderOpts{TenantID: store, UserID: buyer, Status: dbgen.OrderStatusPAID})
	require.NoError(t, w.db.Pool.QueryRow(ctx, `INSERT INTO domain_events (tenant_id, topic, aggregate_id, payload, dispatched_at)
		VALUES ($1, $2, $3, '{"email":"buyer@example.test"}', now()) RETURNING id::text`, store, events.TopicOrderPaid, order.ID).Scan(&event))
	t.Cleanup(func() { _, _ = w.db.Pool.Exec(ctx, `DELETE FROM domain_events WHERE id = $1`, event) })
	enqueue := func(key string) {
		require.NoError(t, queue.Enqueuer{R: w.redis, Prefix: w.prefix}.Enqueue(ctx, queue.Task{
			Kind: notify.EmailDeliveryTask(), IdempotencyKey: key, Payload: fmt.Appendf(nil, `{"eventId":%q,"topic":%q}`, event, events.TopicOrderPaid),
		}))
	}
	enqueue("first")
	select {
	case msg := <-smtp.received:
		require.Contains(t, msg, "buyer@example.test")
	case <-time.After(20 * time.Second):
		t.Fatal("the email was not sent")
	}
	enqueue("second")

	// Its jobs are visible on the metrics listener.
	for _, want := range []string{
		`worker_job_interval_seconds{job="checkout_expiry"} 60`,
		`worker_job_interval_seconds{job="shipment_tracking"} 300`,
		`worker_job_interval_seconds{job="outbox_relay"} 15`,
		`worker_job_interval_seconds{job="product_sales_refresh"} 300`,
		`worker_job_runs_total{job="checkout_expiry",status="success"} 1`,
		`queue_depth{kind="email-delivery"} 1`,
		`toko_db_pool_in_use_ratio`, `redis_client_commands_total`,
	} {
		require.Eventually(t, func() bool { return strings.Contains(w.get(t, "/metrics"), want) }, 10*time.Second, 50*time.Millisecond, want)
	}
	require.Equal(t, "ok", w.get(t, "/health/live"))

	w.Terminate()
	w.WaitOutput("worker shutdown initiated", 5*time.Second)
	time.Sleep(300 * time.Millisecond)
	require.True(t, w.Running(), "it waits for the email under way")
	close(smtp.release)
	require.Zero(t, w.Wait(15*time.Second))

	email := notify.EmailDeliveryTask()
	require.Equal(t, "done", w.redis.Get(ctx, w.prefix+":dedup:"+email+":first").Val())
	require.Zero(t, w.redis.ZCard(ctx, w.prefix+":"+email+":processing").Val())
	require.Equal(t, int64(1), w.redis.ZCard(ctx, w.prefix+":queue:"+email).Val(), "the second email waits for the next worker")
	require.Empty(t, smtp.received, "nothing was sent twice")
	require.Contains(t, w.Output(), "worker shutdown complete")
}

func (w *workerProcess) get(t *testing.T, path string) string {
	t.Helper()
	resp, err := http.Get("http://" + w.metrics + path)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(body)
}

// The start of the log says what runs. Periodic jobs that are switched off are
// a warning in production, and a taken metrics port does not stop the worker.
func TestWorkerProcessLogsWhatRuns(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = taken.Close() }()
	w := startWorker(t, map[string]string{
		"APP_ENV": "production", "JWT_SECRET": strings.Repeat("s", 32), "REFRESH_COOKIE_SECURE": "true", "PAYMENT_SANDBOX": "false",
		"PAYMENT_PROVIDER": "midtrans", "MIDTRANS_SERVER_KEY": "process", "SHIPPING_PROVIDER": "rajaongkir", "RAJAONGKIR_API_KEY": "process",
		"SMTP_HOST": "127.0.0.1", "PUBLIC_BASE_URL": "https://shop.example.test", "CORS_ALLOWED_ORIGINS": "https://shop.example.test",
		"WORKER_JOBS_ENABLED": "", "WORKER_METRICS_ADDR": taken.Addr().String(),
	})
	w.WaitOutput(`"message":"worker starting"`, 20*time.Second)
	w.Terminate()
	require.Zero(t, w.Wait(15*time.Second))
	var start, off, port string
	for line := range strings.Lines(w.Output()) {
		switch {
		case strings.Contains(line, "worker starting"):
			start = line
		case strings.Contains(line, "WORKER_JOBS_ENABLED=false"):
			off = line
		case strings.Contains(line, "metrics listener not started"):
			port = line
		}
	}
	require.Contains(t, start, `"queues":["webhook-delivery","email-delivery","push-delivery"]`)
	require.Contains(t, start, `"jobs":{"outbox_relay":"15s","product_sales_refresh":"5m0s"}`)
	require.Contains(t, off, `"level":"warn"`)
	for _, name := range jobs.Names() {
		require.Contains(t, off, name)
	}
	require.Contains(t, port, `"level":"error"`)
}
