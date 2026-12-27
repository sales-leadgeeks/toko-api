package common

import (
	"encoding/json"
	"maps"
	"net/http"
)

// RequestIDHeader carries the id of the request on every response. The access log
// has the same id.
const RequestIDHeader = "X-Request-Id"

// ErrorBody represents a consistent error payload returned by the API.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// JSON writes the provided value to the response writer as JSON.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// JSONError renders an error response using the canonical error shape. message and
// details are shown to the client: never pass the text of an error that is not
// written for it (use WriteError). A server error also carries the request id as
// details.requestId, so a report of it can be found in the logs.
func JSONError(w http.ResponseWriter, status int, code, message string, details any) {
	if id := w.Header().Get(RequestIDHeader); id != "" && status >= http.StatusInternalServerError {
		details = withRequestID(details, id)
	}
	JSON(w, status, map[string]any{
		"error": ErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

func withRequestID(details any, id string) any {
	fields, isMap := details.(map[string]any)
	if !isMap && details != nil {
		raw, err := json.Marshal(details)
		if err != nil || json.Unmarshal(raw, &fields) != nil {
			return details // not an object: there is no place for the id
		}
	}
	out := map[string]any{"requestId": id}
	maps.Copy(out, fields)
	return out
}
