package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// LogLine is one timestamped line of a container's log.
type LogLine struct {
	Time time.Time
	Text string
}

// LogOptions select a container's log lines. Zero values mean unbounded.
type LogOptions struct {
	Since  time.Time
	Until  time.Time
	Tail   int // the last Tail lines; 0 means all
	Follow bool
}

// maxLogLine bounds one line; longer lines are cut.
const maxLogLine = 16 << 10

// Logs calls fn for each log line of container id, stdout and stderr in the
// order Docker stored them, until the log ends (or, with Follow, ctx ends).
// Since and Until are inclusive; Docker applies Tail before Until.
// fn returning an error stops reading and returns it.
func (c *Client) Logs(ctx context.Context, id string, opt LogOptions, fn func(LogLine) error) error {
	o := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Follow: opt.Follow}
	if !opt.Since.IsZero() {
		o.Since = opt.Since.UTC().Format(time.RFC3339Nano)
	}
	if !opt.Until.IsZero() {
		o.Until = opt.Until.UTC().Format(time.RFC3339Nano)
	}
	if opt.Tail > 0 {
		o.Tail = strconv.Itoa(opt.Tail)
	}
	rc, err := c.api.ContainerLogs(ctx, id, o)
	if err != nil {
		return fmt.Errorf("container logs %s: %w", id, err)
	}
	defer rc.Close()
	pr, pw := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(pw, pw, rc)
		pw.CloseWithError(err)
	}()
	defer func() { _ = pr.Close() }()
	r := bufio.NewReaderSize(pr, 64<<10)
	var last time.Time
	for {
		line, err := readLine(r)
		if len(line) > 0 {
			l := parseLogLine(line)
			// A line Docker gave no time keeps its predecessor's, so it
			// stays in order; before any timed line it stays zero.
			if l.Time.IsZero() {
				l.Time = last
			}
			last = l.Time
			if ferr := fn(l); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read logs %s: %w", id, err)
		}
	}
}

// readLine reads one line without its newline, keeping at most maxLogLine
// bytes of it.
func readLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		chunk, isPrefix, err := r.ReadLine()
		if b.Len() < maxLogLine {
			room := maxLogLine - b.Len()
			if len(chunk) > room {
				chunk = chunk[:room]
			}
			b.Write(chunk)
		}
		if err != nil || !isPrefix {
			return b.String(), err
		}
	}
}

// parseLogLine splits Docker's "<RFC3339Nano> <text>" form.
func parseLogLine(s string) LogLine {
	ts, text, ok := strings.Cut(s, " ")
	if t, err := time.Parse(time.RFC3339Nano, ts); ok && err == nil {
		return LogLine{Time: t.UTC(), Text: text}
	}
	return LogLine{Text: s}
}
