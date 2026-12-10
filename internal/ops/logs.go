package ops

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
)

// maxLogBytes caps each operation's log file, so a noisy build can't fill a small disk.
const maxLogBytes = 2 << 20

const truncatedNote = "[log truncated: limit reached]"

// liveLog is the log file of a running operation plus a wake-up signal for
// readers following it.
type liveLog struct {
	// mu guards every field below.
	mu        sync.Mutex
	f         *os.File
	size      int
	truncated bool
	writeErr  error
	done      bool
	// notify is closed and replaced on every write and at the end.
	notify chan struct{}
}

func (r *Runner) logPath(id string) string { return filepath.Join(r.cfg.LogDir, id+".log") }

func (r *Runner) openLog(id string) (*liveLog, error) {
	if err := os.MkdirAll(r.cfg.LogDir, 0o700); err != nil {
		return nil, fmt.Errorf("create op log dir: %w", err)
	}
	f, err := os.OpenFile(r.logPath(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create op log: %w", err)
	}
	lv := &liveLog{f: f, notify: make(chan struct{})}
	r.mu.Lock()
	r.live[id] = lv
	r.mu.Unlock()
	return lv, nil
}

func (r *Runner) closeLog(id string) {
	r.mu.Lock()
	lv := r.live[id]
	delete(r.live, id)
	r.mu.Unlock()
	if lv == nil {
		return
	}
	lv.mu.Lock()
	defer lv.mu.Unlock()
	if lv.writeErr != nil {
		r.cfg.Logger.Error("write op log", "op_id", id, "err", lv.writeErr)
	}
	if err := lv.f.Close(); err != nil {
		r.cfg.Logger.Error("close op log", "op_id", id, "err", err)
	}
	lv.done = true
	close(lv.notify)
}

// write appends one line per input line, each prefixed with its UTC time.
func (lv *liveLog) write(at time.Time, text string) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	if lv.done || lv.truncated {
		return
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		entry := ts + "\t" + strings.TrimRight(line, "\r") + "\n"
		if lv.size+b.Len()+len(entry) > maxLogBytes {
			b.WriteString(ts + "\t" + truncatedNote + "\n")
			lv.truncated = true
			break
		}
		b.WriteString(entry)
	}
	n, err := io.WriteString(lv.f, b.String())
	lv.size += n
	if err != nil {
		// Usually a full disk: stop writing rather than lose lines silently
		// one at a time; the daemon log records why.
		lv.truncated = true
		lv.writeErr = err
	}
	close(lv.notify)
	lv.notify = make(chan struct{})
}

// state returns the channel that is closed on the next write, and whether
// the log has ended.
func (lv *liveLog) state() (<-chan struct{}, bool) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	return lv.notify, lv.done
}

func (r *Runner) liveLog(id string) *liveLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[id]
}

// Follow calls emit for every line of the operation's log, waiting for new
// lines while it runs, and returns the final operation.
func (r *Runner) Follow(ctx context.Context, id string, emit func(api.LogLine) error) (api.Operation, error) {
	if _, err := r.Get(ctx, id); err != nil {
		return api.Operation{}, err
	}
	// Taken before opening the file: a log that ends in between is then
	// still read to its end.
	lv := r.liveLog(id)
	f, err := os.Open(r.logPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return r.Get(ctx, id)
	}
	if err != nil {
		return api.Operation{}, fmt.Errorf("open op log: %w", err)
	}
	defer f.Close()
	rd := bufio.NewReader(f)
	var partial string
	for {
		var wake <-chan struct{}
		done := true
		if lv != nil {
			wake, done = lv.state()
		}
		for {
			chunk, err := rd.ReadString('\n')
			if errors.Is(err, io.EOF) {
				partial += chunk
				break
			}
			if err != nil {
				return api.Operation{}, fmt.Errorf("read op log: %w", err)
			}
			if err := emit(parseLine(partial + chunk)); err != nil {
				return api.Operation{}, err
			}
			partial = ""
		}
		if done {
			break
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return api.Operation{}, ctx.Err()
		}
	}
	return r.Get(ctx, id)
}

func parseLine(s string) api.LogLine {
	s = strings.TrimSuffix(s, "\n")
	ts, line, ok := strings.Cut(s, "\t")
	if !ok {
		return api.LogLine{Line: s}
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return api.LogLine{Line: s}
	}
	return api.LogLine{Time: t, Line: line}
}
