package observe

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// LogsRequest selects an app environment's container log lines (C21).
type LogsRequest struct {
	App, Env string
	Service  string // empty means every service
	Since    time.Time
	Grep     *regexp.Regexp
	Lines    int // clamped to 1..api.MaxLogLines; 0 means the maximum
	// Cursor returns the lines before it; it comes from an earlier answer.
	Cursor string
}

// Paging reads each container's log backwards in windows. A grep that
// matches rarely scans at most scanWindows windows per call, then answers
// with what it found and a cursor to continue.
const (
	logWindow   = 1000
	scanWindows = 10
)

type source struct {
	service string
	id      string
}

// Check reports whether req names an existing app environment and service.
func (s *Service) Check(ctx context.Context, req LogsRequest) error {
	_, err := s.sources(ctx, req)
	return err
}

// sources returns the containers of the environment's runtime generation.
func (s *Service) sources(ctx context.Context, req LogsRequest) ([]source, error) {
	e, err := s.cfg.Store.Env(ctx, req.App, req.Env)
	if errors.Is(err, store.ErrNotFound) {
		return nil, api.Errorf(api.CodeNotFound, "no app %s/%s", req.App, req.Env).WithNext("kajo status")
	}
	if err != nil {
		return nil, err
	}
	cs, err := s.cfg.Docker.ListManaged(ctx, docker.RoleApp)
	if err != nil {
		return nil, err
	}
	var out []source
	for _, c := range cs {
		l := c.Labels
		if l[docker.LabelApp] != e.App || l[docker.LabelEnv] != e.Name || l[docker.LabelOp] != e.ActiveOpID || e.ActiveOpID == "" {
			continue
		}
		if req.Service != "" && l[docker.LabelService] != req.Service {
			continue
		}
		out = append(out, source{service: l[docker.LabelService], id: c.ID})
	}
	if req.Service != "" && len(out) == 0 {
		return nil, api.Errorf(api.CodeNotFound, "%s/%s has no running service %s", req.App, req.Env, req.Service).WithNext("kajo status")
	}
	slices.SortFunc(out, func(a, b source) int { return cmp.Compare(a.service, b.service) })
	return out, nil
}

func clampLines(n int) int {
	if n <= 0 || n > api.MaxLogLines {
		return api.MaxLogLines
	}
	return n
}

// ParseCursor reads a cursor from an earlier answer.
func ParseCursor(c string) (time.Time, error) {
	if c == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, c)
	if err != nil {
		return time.Time{}, api.Errorf(api.CodeMissingFlag, "invalid cursor %q", c).WithHint("pass a cursor exactly as an earlier answer returned it")
	}
	return t, nil
}

// Logs returns the newest matching lines, oldest first, capped at
// api.MaxLogLines and api.MaxLogBytes, with a cursor to page back.
func (s *Service) Logs(ctx context.Context, req LogsRequest) (api.AppLogs, error) {
	until, err := ParseCursor(req.Cursor)
	if err != nil {
		return api.AppLogs{}, err
	}
	srcs, err := s.sources(ctx, req)
	if err != nil {
		return api.AppLogs{}, err
	}
	n := clampLines(req.Lines)
	var acc []api.AppLogLine // oldest first
	more := false
	for range scanWindows {
		var batch []api.AppLogLine
		var boundary time.Time
		more = false
		for _, src := range srcs {
			raw := 0
			var lines []api.AppLogLine
			err := s.cfg.Docker.Logs(ctx, src.id, docker.LogOptions{Since: req.Since, Until: until, Tail: logWindow}, func(l docker.LogLine) error {
				raw++
				// Docker's until is inclusive; the cursor line was already sent.
				if until.IsZero() || l.Time.Before(until) {
					lines = append(lines, api.AppLogLine{Time: l.Time, Service: src.service, Line: l.Text})
				}
				return nil
			})
			if err != nil {
				return api.AppLogs{}, err
			}
			if raw >= logWindow && len(lines) > 0 {
				more = true
				// Older lines of this container are unread, so nothing older
				// than its oldest read line can be answered yet.
				if oldest := lines[0].Time; boundary.IsZero() || oldest.After(boundary) {
					boundary = oldest
				}
			}
			batch = append(batch, lines...)
		}
		if more {
			batch = slices.DeleteFunc(batch, func(l api.AppLogLine) bool { return l.Time.Before(boundary) })
		}
		slices.SortStableFunc(batch, func(a, b api.AppLogLine) int { return a.Time.Compare(b.Time) })
		if req.Grep != nil {
			batch = slices.DeleteFunc(batch, func(l api.AppLogLine) bool { return !req.Grep.MatchString(l.Line) })
		}
		acc = append(batch, acc...)
		if !more || len(acc) >= n {
			break
		}
		until = boundary
	}

	start, size := len(acc), 0
	for start > 0 && len(acc)-start < n {
		next := size + len(acc[start-1].Line)
		if next > api.MaxLogBytes && start < len(acc) {
			break
		}
		start--
		size = next
	}
	out := api.AppLogs{Lines: acc[start:]}
	switch {
	case start > 0:
		out.Cursor = acc[start].Time.Format(time.RFC3339Nano)
	case more && len(acc) > 0:
		out.Cursor = acc[0].Time.Format(time.RFC3339Nano)
	case more:
		out.Cursor = until.Format(time.RFC3339Nano)
	}
	if out.Lines == nil {
		out.Lines = []api.AppLogLine{}
	}
	return out, nil
}

// reattachDelay is how long Follow waits before looking for containers again.
const reattachDelay = time.Second

// Follow sends the last lines and then new ones as they are written, until
// ctx ends. It follows a deploy to its new containers.
func (s *Service) Follow(ctx context.Context, req LogsRequest, fn func(api.AppLogLine) error) error {
	n := clampLines(req.Lines)
	var mu sync.Mutex // serializes fn and guards seen
	seen := map[string]time.Time{}
	var stop error // fn's error ends Follow
	first := true
	for {
		srcs, err := s.sources(ctx, req)
		if err != nil {
			return err
		}
		errs := make([]error, len(srcs))
		var wg sync.WaitGroup
		for i, src := range srcs {
			mu.Lock()
			last, attached := seen[src.id]
			mu.Unlock()
			opt := docker.LogOptions{Follow: true, Since: req.Since}
			switch {
			case attached:
				opt.Since = last.Add(time.Nanosecond)
			case first:
				opt.Tail = n
			default:
				opt.Tail = api.MaxLogLines // a new generation: its lines so far
			}
			wg.Go(func() {
				errs[i] = s.cfg.Docker.Logs(ctx, src.id, opt, func(l docker.LogLine) error {
					mu.Lock()
					defer mu.Unlock()
					seen[src.id] = l.Time
					if req.Grep != nil && !req.Grep.MatchString(l.Text) {
						return nil
					}
					if err := fn(api.AppLogLine{Time: l.Time, Service: src.service, Line: l.Text}); err != nil {
						stop = err
						return err
					}
					return nil
				})
			})
		}
		wg.Wait()
		first = false
		if ctx.Err() != nil {
			return nil
		}
		if stop != nil {
			return stop
		}
		for _, err := range errs {
			if err != nil {
				s.cfg.Logger.Debug("log stream ended", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reattachDelay):
		}
	}
}
