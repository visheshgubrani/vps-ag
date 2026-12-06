package daemon

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/visheshgubrani/kajo/internal/api"
)

// writeJSON writes v with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, v, jsontext.EscapeForHTML(false))
}

// writeError writes err as an API error. Unexpected errors are logged in
// full and reach the client only as internal.
func writeError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		apiErr = &api.Error{Code: api.CodeInternal, Message: "internal error; see the daemon log"}
	}
	writeJSON(w, apiErr.Code.HTTPStatus(), apiErr)
}

// sse writes Server-Sent Events.
type sse struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newSSE(w http.ResponseWriter) *sse {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return &sse{w: w, rc: http.NewResponseController(w)}
}

// send writes one event whose data is v as JSON, and flushes it.
func (s *sse) send(event string, v any) error {
	b, err := json.Marshal(v, jsontext.EscapeForHTML(false))
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	//nolint:gosec // G705: an event stream of JSON-encoded data, not HTML
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return fmt.Errorf("write event: %w", err)
	}
	if err := s.rc.Flush(); err != nil {
		return fmt.Errorf("flush event: %w", err)
	}
	return nil
}
