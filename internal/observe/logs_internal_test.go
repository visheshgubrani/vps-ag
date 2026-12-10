package observe

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
)

// fakeLogs serves recorded container logs with Docker's bounds: Since and
// Until inclusive.
type fakeLogs map[string][]docker.LogLine

func (f fakeLogs) read(_ context.Context, id string, opt docker.LogOptions, fn func(docker.LogLine) error) error {
	for _, l := range f[id] {
		if !opt.Since.IsZero() && l.Time.Before(opt.Since) {
			continue
		}
		if !opt.Until.IsZero() && l.Time.After(opt.Until) {
			break
		}
		if err := fn(l); err != nil {
			return err
		}
	}
	return nil
}

var t0 = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// pageAll pages back until the cursor runs out and returns every line,
// oldest first, checking each page's caps.
func pageAll(t *testing.T, s *Service, srcs []source, grep *regexp.Regexp, n int) []pageLine {
	t.Helper()
	var all []pageLine
	cur := cursor{}
	for calls := 0; ; calls++ {
		if calls > 10000 {
			t.Fatal("paging does not end")
		}
		page, next, err := s.page(t.Context(), srcs, time.Time{}, grep, n, cur)
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, l := range page {
			size += len(l.Line)
		}
		if len(page) > n || size > api.MaxLogBytes {
			t.Fatalf("page of %d lines, %d bytes", len(page), size)
		}
		if next != nil && len(page) == 0 {
			t.Fatal("an empty page with a cursor")
		}
		all = append(page, all...)
		if next == nil {
			return all
		}
		// The cursor survives its text form.
		parsed, err := ParseCursor(next.String())
		if err != nil || parsed != *next {
			t.Fatalf("cursor %v round-trips as %v, %v", *next, parsed, err)
		}
		cur = parsed
	}
}

func texts(ls []pageLine) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Service + ":" + l.Line
	}
	return out
}

func TestPagingReachesTheOldestLine(t *testing.T) {
	t.Parallel()
	logs := fakeLogs{}
	var want []string
	for i := range 3000 {
		logs["c1"] = append(logs["c1"], docker.LogLine{Time: t0.Add(time.Duration(i) * time.Millisecond), Text: fmt.Sprint("line ", i)})
		want = append(want, fmt.Sprint("web:line ", i))
	}
	s := &Service{readLogs: logs.read}
	srcs := []source{{service: "web", id: "c1"}}
	if got := texts(pageAll(t, s, srcs, nil, 200)); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("paged %d lines, want all 3000 once in order", len(got))
	}
	// A sparse grep finds lines far older than any window.
	got := texts(pageAll(t, s, srcs, regexp.MustCompile(`^line (5|2995)$`), 200))
	if strings.Join(got, ",") != "web:line 5,web:line 2995" {
		t.Errorf("sparse grep = %v", got)
	}
}

// Lines that share a timestamp, across services and at the byte cap, are
// each returned exactly once.
func TestPagingSplitsEqualTimestamps(t *testing.T) {
	t.Parallel()
	logs := fakeLogs{}
	want := map[string]bool{}
	for i := range 90 {
		at := t0.Add(time.Duration(i/30) * time.Second) // 30 lines per instant
		for _, id := range []string{"a1", "b1"} {
			text := fmt.Sprintf("%s %d", id, i)
			logs[id] = append(logs[id], docker.LogLine{Time: at, Text: text})
			want[map[string]string{"a1": "api", "b1": "web"}[id]+":"+text] = true
		}
	}
	s := &Service{readLogs: logs.read}
	srcs := []source{{service: "api", id: "a1"}, {service: "web", id: "b1"}}
	for _, n := range []int{1, 7, 29, 200} {
		got := texts(pageAll(t, s, srcs, nil, n))
		seen := map[string]bool{}
		for _, g := range got {
			if seen[g] || !want[g] {
				t.Fatalf("n=%d: %q returned twice or unknown", n, g)
			}
			seen[g] = true
		}
		if len(seen) != len(want) {
			t.Errorf("n=%d: %d of %d lines", n, len(seen), len(want))
		}
	}

	// 10 KB lines at one instant: the byte cap cuts inside the tie.
	big := fakeLogs{}
	for i := range 10 {
		big["c1"] = append(big["c1"], docker.LogLine{Time: t0, Text: fmt.Sprintf("%02d %s", i, strings.Repeat("x", 10<<10))})
	}
	s = &Service{readLogs: big.read}
	got := pageAll(t, s, []source{{service: "web", id: "c1"}}, nil, 200)
	if len(got) != 10 {
		t.Fatalf("got %d big lines, want 10", len(got))
	}
	for i, l := range got {
		if !strings.HasPrefix(l.Line, fmt.Sprintf("%02d ", i)) {
			t.Errorf("big line %d = %.3s", i, l.Line)
		}
	}
}

func TestUntimedLinesNeverMakeAZeroCursor(t *testing.T) {
	t.Parallel()
	logs := fakeLogs{"c1": {{Text: "no time"}}}
	for i := range 5 {
		logs["c1"] = append(logs["c1"], docker.LogLine{Time: t0.Add(time.Duration(i) * time.Second), Text: fmt.Sprint(i)})
	}
	s := &Service{readLogs: logs.read}
	page, next, err := s.page(t.Context(), []source{{service: "web", id: "c1"}}, time.Time{}, nil, 5, cursor{})
	if err != nil || len(page) != 5 || next != nil {
		t.Fatalf("page = %d lines, next %v, %v", len(page), next, err)
	}
	_, next, _ = s.page(t.Context(), []source{{service: "web", id: "c1"}}, time.Time{}, nil, 2, cursor{})
	if next == nil || next.Time.IsZero() {
		t.Errorf("cursor = %v", next)
	}
	for _, bad := range []string{"0001-01-01T00:00:00Z~0", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z~-1", "yesterday~1"} {
		if _, err := ParseCursor(bad); err == nil {
			t.Errorf("ParseCursor(%q) accepted", bad)
		}
	}
}
