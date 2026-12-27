package app

import (
	"errors"
	"net/http"
	"time"

	"github.com/noah-isme/backend-toko/internal/httpserver"
)

const (
	// maxHeld is how much of an answer waits until the request has given its slot back.
	maxHeld = 256 << 10
	// sendWithin is how long a client may take for the beginning of an answer, and
	// sendRate how fast it has to read the rest, but it has at most sendMax.
	sendWithin = 10 * time.Second
	sendRate   = 64 << 10 // bytes per second
	sendMax    = time.Minute
)

// heldAnswer keeps what a handler writes back until the work for it is done. A client that does not read
// then keeps its own connection, but none of the slots that all requests share. Streams
// and large files pass through.
type heldAnswer struct {
	http.ResponseWriter
	status int
	body   []byte
	direct bool
	// large is asked before an answer of more than maxHeld bytes is sent: it moves the
	// request to the slots for transfers, or refuses.
	large   func() bool
	refused bool
	// deadline: the handler chose how long the client may take (httpserver.KeepOpen).
	deadline bool
}

// Unwrap lets http.ResponseController reach the server's writer.
func (a *heldAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *heldAnswer) WriteHeader(status int) {
	switch {
	case a.refused:
	case a.direct || status < http.StatusOK:
		a.ResponseWriter.WriteHeader(status)
	case a.status == 0:
		a.status = status
	}
}

func (a *heldAnswer) Write(p []byte) (int, error) {
	if !a.direct && len(a.body)+len(p) <= maxHeld {
		if a.status == 0 {
			a.status = http.StatusOK
		}
		a.body = append(a.body, p...)
		return len(p), nil
	}
	if a.refused {
		return 0, errTooManyTransfers
	}
	if !a.direct && !a.large() {
		a.refuse()
		return 0, errTooManyTransfers
	}
	if err := a.send(); err != nil {
		return 0, err
	}
	return a.write(p)
}

var errTooManyTransfers = errors.New("too many transfers of one client")

func (a *heldAnswer) refuse() {
	a.refused, a.direct, a.body = true, true, nil
	for _, name := range []string{"Content-Disposition", "Content-Length", "ETag", "Last-Modified"} {
		a.Header().Del(name)
	}
	a.Header().Set("Cache-Control", "no-store")
	tooManyTransfers(a.ResponseWriter)
}

// FlushError sends what there is, and everything that follows at once.
func (a *heldAnswer) FlushError() error {
	if err := a.send(); err != nil {
		return err
	}
	return http.NewResponseController(a.ResponseWriter).Flush()
}

func (a *heldAnswer) Flush() { _ = a.FlushError() }

func (a *heldAnswer) SetWriteDeadline(at time.Time) error {
	a.deadline = true
	return http.NewResponseController(a.ResponseWriter).SetWriteDeadline(at)
}

// send passes on what was held back.
func (a *heldAnswer) send() error {
	if a.direct {
		return nil
	}
	a.direct = true
	if a.status != 0 {
		a.ResponseWriter.WriteHeader(a.status)
	}
	if len(a.body) == 0 {
		return nil
	}
	body := a.body
	a.body = nil
	_, err := a.write(body)
	return err
}

func (a *heldAnswer) write(p []byte) (int, error) {
	if !a.deadline {
		if err := httpserver.KeepOpen(a.ResponseWriter, min(sendWithin+time.Duration(len(p)/sendRate)*time.Second, sendMax)); err != nil {
			return 0, err
		}
	}
	return a.ResponseWriter.Write(p)
}
