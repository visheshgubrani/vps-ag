package daemon

import (
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/observe"
)

func (s *Server) appsStatus(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeError(w, r, s.log, api.Errorf(api.CodeInternal, "status is not available on this daemon"))
		return
	}
	st, err := s.observe.Status(r.Context())
	if err != nil {
		writeError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// maxGrep bounds a --grep pattern; Go's regexp runs in linear time.
const maxGrep = 1024

func (s *Server) appLogs(w http.ResponseWriter, r *http.Request) {
	req, follow, err := parseLogsQuery(r, s.now())
	if err != nil {
		writeError(w, r, s.log, err)
		return
	}
	if s.observe == nil {
		writeError(w, r, s.log, api.Errorf(api.CodeInternal, "logs are not available on this daemon"))
		return
	}
	if !follow {
		logs, err := s.observe.Logs(r.Context(), req)
		if err != nil {
			writeError(w, r, s.log, err)
			return
		}
		writeJSON(w, http.StatusOK, logs)
		return
	}
	// Unknown app or service: answer with an error before the stream starts.
	if err := s.observe.Check(r.Context(), req); err != nil {
		writeError(w, r, s.log, err)
		return
	}
	events := newSSE(w)
	if err := s.observe.Follow(r.Context(), req, func(l api.AppLogLine) error {
		return events.send(api.EventAppLog, l)
	}); err != nil && r.Context().Err() == nil {
		s.log.Warn("follow app logs", "app", req.App, "err", err)
	}
}

func parseLogsQuery(r *http.Request, now time.Time) (observe.LogsRequest, bool, error) {
	q := r.URL.Query()
	req := observe.LogsRequest{App: r.PathValue("app"), Env: r.PathValue("env"), Service: q.Get("service"), Cursor: q.Get("cursor")}
	bad := func(format string, args ...any) error {
		return api.Errorf(api.CodeMissingFlag, format, args...)
	}
	if v := q.Get("since"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			req.Since = now.Add(-d)
		} else if t, err := time.Parse(time.RFC3339, v); err == nil {
			req.Since = t
		} else {
			return req, false, bad("invalid since %q: use a duration such as 15m or an RFC 3339 time", v)
		}
	}
	if v := q.Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return req, false, bad("invalid lines %q: use 1 to %d", v, api.MaxLogLines)
		}
		req.Lines = n
	}
	if v := q.Get("grep"); v != "" {
		if len(v) > maxGrep {
			return req, false, bad("grep pattern is over %d bytes", maxGrep)
		}
		re, err := regexp.Compile(v)
		if err != nil {
			return req, false, bad("invalid grep pattern: %v", err)
		}
		req.Grep = re
	}
	follow := false
	if v := q.Get("follow"); v != "" {
		f, err := strconv.ParseBool(v)
		if err != nil {
			return req, false, bad("invalid follow %q", v)
		}
		follow = f
	}
	if follow && req.Cursor != "" {
		return req, false, bad("cursor and follow can't be combined")
	}
	return req, follow, nil
}
