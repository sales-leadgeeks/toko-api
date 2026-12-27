package obs_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/obs"
)

func TestRequestIDIsSentBack(t *testing.T) {
	var seen string
	handler := obs.RequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = middleware.GetReqID(r.Context())
	}))
	for name, tc := range map[string]struct {
		sent string
		kept bool
	}{
		"none":       {"", false},
		"usable":     {"proxy/abc-123.4", true},
		"with space": {"a b", false},
		"not ascii":  {"é", false},
		"too long":   {strings.Repeat("a", 129), false},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.sent != "" {
				req.Header.Set("X-Request-Id", tc.sent)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			got := rec.Header().Get("X-Request-Id")
			if got == "" || got != seen {
				t.Fatalf("header %q, context %q", got, seen)
			}
			if (got == tc.sent) != tc.kept {
				t.Fatalf("sent %q, got %q", tc.sent, got)
			}
		})
	}
}

func TestRecovererAnswersAndLogsAPanic(t *testing.T) {
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	serve := func(h http.HandlerFunc) *httptest.ResponseRecorder {
		logs.Reset()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("X-Request-Id", "r1")
		obs.RequestID(obs.RequestLogger{Logger: logger}.Middleware(obs.Recoverer(logger)(h))).ServeHTTP(rec, req)
		return rec
	}

	rec := serve(func(http.ResponseWriter, *http.Request) { panic("secret state") })
	var body struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Details map[string]string `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	if rec.Code != 500 || rec.Header().Get("Content-Type") != "application/json" || body.Error.Code != "INTERNAL" || body.Error.Details["requestId"] != "r1" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("the answer holds the panic value: %s", rec.Body)
	}
	for _, want := range []string{"secret state", "request_test.go", `"request_id":"r1"`, `"status":500`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q: %s", want, logs.String())
		}
	}

	rec = serve(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	})
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Fatalf("an answer that has started must stay as it is, got %d %q", rec.Code, rec.Body)
	}

	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Fatalf("http.ErrAbortHandler must reach the server, got %v", p)
		}
	}()
	serve(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
}
