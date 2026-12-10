package observe

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// LogsRequest selects an app environment's container log lines.
type LogsRequest struct {
	App, Env string
	Service  string // empty means every service
	Since    time.Time
	Grep     *regexp.Regexp
	Lines    int // clamped to 1..api.MaxLogLines; 0 means the maximum
	// Cursor returns the lines before it; it comes from an earlier answer.
	Cursor string
}

type source struct {
	service string
	id      string
}

// Check reports whether req names an existing app environment and service.
func (s *Service) Check(ctx context.Context, req LogsRequest) error {
	_, err := s.sources(ctx, req)
	return err
}

// sources returns the containers of the environment's runtime generation,
// ordered by service and ID, which is also the order of lines that share a
// timestamp.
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
	sortSources(out)
	return out, nil
}

func sortSources(srcs []source) {
	slices.SortFunc(srcs, func(a, b source) int {
		return cmp.Or(cmp.Compare(a.service, b.service), cmp.Compare(a.id, b.id))
	})
}

func clampLines(n int) int {
	if n <= 0 || n > api.MaxLogLines {
		return api.MaxLogLines
	}
	return n
}

// cursor marks where a page ended: lines before Time, plus the lines at
// Time not yet returned. Lines can share a timestamp across services, so
// Seen counts those at Time that earlier pages already returned.
type cursor struct {
	Time time.Time
	Seen int
}

func (c cursor) String() string {
	return c.Time.UTC().Format(time.RFC3339Nano) + "~" + strconv.Itoa(c.Seen)
}

// ParseCursor reads a cursor from an earlier answer.
func ParseCursor(s string) (cursor, error) {
	if s == "" {
		return cursor{}, nil
	}
	bad := api.Errorf(api.CodeMissingFlag, "invalid cursor %q", s).WithHint("pass a cursor exactly as an earlier answer returned it")
	ts, seen, ok := strings.Cut(s, "~")
	n, err := strconv.Atoi(seen)
	if !ok || err != nil || n < 0 {
		return cursor{}, bad
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || t.IsZero() {
		return cursor{}, bad
	}
	return cursor{Time: t.UTC(), Seen: n}, nil
}

// Logs returns the newest matching lines, oldest first, capped at
// api.MaxLogLines and api.MaxLogBytes, with a cursor to page back.
func (s *Service) Logs(ctx context.Context, req LogsRequest) (api.AppLogs, error) {
	cur, err := ParseCursor(req.Cursor)
	if err != nil {
		return api.AppLogs{}, err
	}
	srcs, err := s.sources(ctx, req)
	if err != nil {
		return api.AppLogs{}, err
	}
	lines, next, err := s.page(ctx, srcs, req.Since, req.Grep, clampLines(req.Lines), cur)
	if err != nil {
		return api.AppLogs{}, err
	}
	out := api.AppLogs{Lines: make([]api.AppLogLine, len(lines))}
	for i, l := range lines {
		out.Lines[i] = l.AppLogLine
	}
	if next != nil {
		out.Cursor = next.String()
	}
	return out, nil
}

// pageLine is a log line with its place in the global order: time, then
// source, then position in its container's log.
type pageLine struct {
	api.AppLogLine
	src, idx int
}

func compareLines(a, b pageLine) int {
	return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.src, b.src), cmp.Compare(a.idx, b.idx))
}

// page returns the newest matching lines before cur, within n lines and
// api.MaxLogBytes, and the cursor for older ones (nil when there are none).
// Docker applies tail before until, so each container's log is read up to
// the cursor in one pass, keeping only its newest n matching lines.
func (s *Service) page(ctx context.Context, srcs []source, since time.Time, grep *regexp.Regexp, n int, cur cursor) ([]pageLine, *cursor, error) {
	type result struct {
		recent  []pageLine // the newest n lines before cur.Time, oldest first
		ties    []pageLine // lines at cur.Time
		dropped bool       // older lines exist beyond recent
		err     error
	}
	results := make([]result, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Go(func() {
			r := &results[i]
			idx := 0
			r.err = s.readLogs(ctx, src.id, docker.LogOptions{Since: since, Until: cur.Time}, func(l docker.LogLine) error {
				idx++
				// A line whose time Docker didn't give can't be placed or paged.
				if l.Time.IsZero() || (grep != nil && !grep.MatchString(l.Text)) {
					return nil
				}
				pl := pageLine{Time: l.Time, Service: src.service, Line: l.Text, src: i, idx: idx}
				switch {
				case cur.Time.IsZero() || l.Time.Before(cur.Time):
					if len(r.recent) == n {
						r.recent, r.dropped = r.recent[1:], true
					}
					r.recent = append(r.recent, pl)
				case l.Time.Equal(cur.Time):
					r.ties = append(r.ties, pl)
				}
				return nil
			})
		})
	}
	wg.Wait()

	var all, ties []pageLine
	dropped := false
	for _, r := range results {
		if r.err != nil {
			return nil, nil, r.err
		}
		all = append(all, r.recent...)
		ties = append(ties, r.ties...)
		dropped = dropped || r.dropped
	}
	// The last cur.Seen lines at the cursor's time were already returned.
	slices.SortFunc(ties, compareLines)
	all = append(all, ties[:max(0, len(ties)-cur.Seen)]...)
	slices.SortFunc(all, compareLines)

	start, size := len(all), 0
	for start > 0 && len(all)-start < n {
		next := size + len(all[start-1].Line)
		if next > api.MaxLogBytes && start < len(all) {
			break
		}
		start--
		size = next
	}
	page := all[start:]
	if start == 0 && !dropped {
		return page, nil, nil
	}
	next := cursor{Time: page[0].Time}
	for _, l := range page {
		if l.Time.Equal(next.Time) {
			next.Seen++
		}
	}
	if next.Time.Equal(cur.Time) {
		next.Seen += cur.Seen
	}
	return page, &next, nil
}

// reattachDelay is how long Follow waits before looking for containers again.
const reattachDelay = time.Second

// Follow sends the newest lines, within the same line and byte budget as
// Logs, then new ones as they are written, until ctx ends. After a deploy
// it moves to the new containers, starting with their newest lines.
func (s *Service) Follow(ctx context.Context, req LogsRequest, fn func(api.AppLogLine) error) error {
	n := clampLines(req.Lines)
	var mu sync.Mutex // serializes fn and guards from and stop
	from := map[string]time.Time{}
	var stop error // fn's error ends Follow
	send := func(l api.AppLogLine) error {
		if err := fn(l); err != nil {
			stop = err
			return err
		}
		return nil
	}
	for {
		srcs, err := s.sources(ctx, req)
		if err != nil {
			return err
		}
		var fresh []source
		for _, src := range srcs {
			if _, ok := from[src.id]; !ok {
				fresh = append(fresh, src)
			}
		}
		if len(fresh) > 0 {
			start := time.Now()
			backlog, _, err := s.page(ctx, fresh, req.Since, req.Grep, n, cursor{})
			if err != nil {
				return err
			}
			for _, src := range fresh {
				from[src.id] = start
			}
			for _, l := range backlog {
				if err := send(l.AppLogLine); err != nil {
					return err
				}
				from[fresh[l.src].id] = l.Time.Add(time.Nanosecond)
			}
		}
		var wg sync.WaitGroup
		for _, src := range srcs {
			opt := docker.LogOptions{Follow: true, Since: from[src.id]}
			wg.Go(func() {
				err := s.readLogs(ctx, src.id, opt, func(l docker.LogLine) error {
					mu.Lock()
					defer mu.Unlock()
					if !l.Time.IsZero() {
						from[src.id] = l.Time.Add(time.Nanosecond)
					}
					if req.Grep != nil && !req.Grep.MatchString(l.Text) {
						return nil
					}
					return send(api.AppLogLine{Time: l.Time, Service: src.service, Line: l.Text})
				})
				if err != nil && ctx.Err() == nil {
					s.cfg.Logger.Debug("log stream ended", "container", src.id, "err", err)
				}
			})
		}
		wg.Wait()
		if ctx.Err() != nil {
			return nil
		}
		if stop != nil {
			return stop
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reattachDelay):
		}
	}
}
