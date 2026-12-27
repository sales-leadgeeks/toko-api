package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/proc"
)

func TestMain(m *testing.M) { proc.Main(m, main) }

type apiProcess struct {
	*proc.Process
	addr string
}

// startAPI runs the API as its own process on the test's database and Redis,
// and waits until it is ready.
func startAPI(t *testing.T, env map[string]string) *apiProcess {
	t.Helper()
	for _, name := range []string{"TEST_DATABASE_URL", "REDIS_URL"} {
		if os.Getenv(name) == "" {
			t.Skip(name + " not set; skipping the process test")
		}
	}
	all := map[string]string{
		"APP_ENV": "development", "DATABASE_URL": os.Getenv("TEST_DATABASE_URL"), "JWT_SECRET": "process",
		"PORT": proc.FreePort(t), "PAYMENT_PROVIDER": "stub", "SHIPPING_PROVIDER": "rajaongkir-mock",
		"OBS_ENABLE_TRACING": "false", "RATE_LIMIT_REDIS_PREFIX": "process-rl:",
	}
	for k, v := range env {
		all[k] = v
	}
	p := &apiProcess{Process: proc.Start(t, all), addr: "127.0.0.1:" + all["PORT"]}
	require.Eventually(t, func() bool { return p.status("/health/ready") == http.StatusOK || !p.Running() }, 20*time.Second, 50*time.Millisecond)
	require.True(t, p.Running(), "the API exited")
	return p
}

// status returns the answer's status code, or 0 when the connection failed.
func (p *apiProcess) status(path string) int {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + p.addr + path)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// After SIGTERM the real API turns readiness off, keeps answering for the
// drain, refuses new connections, finishes the request in flight and exits 0.
func TestAPIProcessShutsDownInOrder(t *testing.T) {
	p := startAPI(t, map[string]string{"API_SHUTDOWN_DRAIN_SEC": "1", "API_MAX_SHUTDOWN_GRACE_SEC": "20"})

	// A request whose body is still on its way is in flight.
	conn, err := net.Dial("tcp", p.addr)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	body := `{"order_id":"none"}`
	_, err = io.WriteString(conn, "POST /api/v1/webhooks/payment/midtrans HTTP/1.1\r\nHost: api\r\nContent-Type: application/json\r\nContent-Length: 19\r\n\r\n"+body[:5])
	require.NoError(t, err)
	require.Eventually(t, func() bool { return p.inFlight() == 2 }, 5*time.Second, 20*time.Millisecond, "the other one is the metrics request")

	p.Terminate()
	require.Eventually(t, func() bool { return p.status("/health/ready") == http.StatusServiceUnavailable }, 900*time.Millisecond, 10*time.Millisecond)
	require.Equal(t, http.StatusOK, p.status("/health/live"), "requests are answered during the drain")
	require.Eventually(t, func() bool { return p.status("/health/live") == 0 }, 5*time.Second, 20*time.Millisecond)
	require.True(t, p.Running(), "it waits for the request in flight")

	_, err = io.WriteString(conn, body[5:])
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, string(answer))
	require.Contains(t, string(answer), "INVALID_SIGNATURE")
	require.Zero(t, p.Wait(10*time.Second))
	require.Contains(t, p.Output(), `"message":"server stopped"`)
}

func (p *apiProcess) inFlight() int {
	resp, err := http.Get("http://" + p.addr + "/metrics")
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	lines := bufio.NewScanner(resp.Body)
	for lines.Scan() {
		if v, ok := strings.CutPrefix(lines.Text(), "toko_http_in_flight_requests "); ok {
			return int(v[0] - '0')
		}
	}
	return 0
}

// The API does not start without Redis: a deploy with a wrong REDIS_URL fails
// its health check instead of running without rate limits and queues.
func TestAPIProcessNeedsRedisToStart(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping the process test")
	}
	conn, err := pgx.Connect(context.Background(), url)
	require.NoError(t, err)
	require.NoError(t, conn.Close(context.Background()))
	p := proc.Start(t, map[string]string{
		"APP_ENV": "development", "DATABASE_URL": url, "JWT_SECRET": "process", "OBS_ENABLE_TRACING": "false",
		"REDIS_URL": "redis://127.0.0.1:" + proc.FreePort(t), "PORT": proc.FreePort(t),
	})
	require.Equal(t, 1, p.Wait(20*time.Second))
	require.Contains(t, p.Output(), "ping redis")
}
