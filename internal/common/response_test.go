package common

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONErrorCarriesTheRequestIDOfServerErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		id      string
		details any
		want    string
	}{
		"server error":        {500, "r1", nil, `"details":{"requestId":"r1"}`},
		"with details":        {502, "r1", map[string]any{"retryable": true}, `"details":{"requestId":"r1","retryable":true}`},
		"with a struct":       {502, "r1", struct{ Sent int }{2}, `"details":{"Sent":2,"requestId":"r1"}`},
		"with a list":         {500, "r1", []int{1}, `"details":[1]`},
		"client error":        {404, "r1", nil, `"message":"m"}`},
		"no id":               {500, "", nil, `"message":"m"}`},
		"client with details": {409, "r1", map[string]any{"retryable": true}, `"details":{"retryable":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if tc.id != "" {
				rec.Header().Set(RequestIDHeader, tc.id)
			}
			JSONError(rec, tc.status, "C", "m", tc.details)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("got %d %s, want %s", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

func TestWriteErrorKeepsTheCauseOutOfTheAnswer(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(context.Background())
	for name, tc := range map[string]struct {
		err    error
		status int
		want   string
	}{
		"unknown error": {errors.New("dial tcp 10.0.0.1"), 500, `"code":"LIST_FAILED","message":"failed to list orders"`},
		"client error":  {ErrBadRequest("page is too large"), 400, `"code":"BAD_REQUEST","message":"page is too large"`},
		"wrapped cause": {NewAppError("CONFLICT", "slug is taken", 409, errors.New("dial tcp 10.0.0.1")), 409, `"code":"CONFLICT","message":"slug is taken"`},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteCodedError(rec, req, tc.err, "LIST_FAILED", "list orders")
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.want)
			}
			if strings.Contains(rec.Body.String(), "10.0.0.1") {
				t.Fatalf("the answer holds the cause: %s", rec.Body)
			}
		})
	}
}
