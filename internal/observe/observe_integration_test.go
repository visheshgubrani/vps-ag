//go:build integration

package observe_test

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/itest"
	"github.com/visheshgubrani/kajo/internal/observe"
)

const logsDockerfile = `FROM busybox:1.37
RUN mkdir /www && echo ok > /www/index.html
COPY start.sh /start.sh
CMD ["sh", "/start.sh"]
`

// 2500 short lines, 100 lines of about 1 KB, then one last line: more than
// the 1000 lines a tail-based reader would ever see.
const logsStart = `i=0
while [ $i -lt 2500 ]; do echo "line $i"; i=$((i+1)); done
long=$(head -c 1000 /dev/zero | tr '\0' 'x')
i=0
while [ $i -lt 100 ]; do echo "long $i $long"; i=$((i+1)); done
echo "last line"
exec httpd -f -p 8080 -h /www
`

const totalLines = 2601

func logsApp(e *itest.Env) {
	dir := e.App("itest-logs", map[string]string{"Dockerfile": logsDockerfile, "start.sh": logsStart})
	e.MustDeploy(dir)
	e.Expect("web.itest-logs.203-0-113-7.sslip.io", "ok")
}

func req(r observe.LogsRequest) observe.LogsRequest {
	r.App, r.Env = "itest-logs", "production"
	return r
}

// pageAll pages back from the newest lines until the cursor runs out and
// returns every line, oldest first.
func pageAll(t *testing.T, e *itest.Env, r observe.LogsRequest) (all []api.AppLogLine, calls int) {
	t.Helper()
	for {
		calls++
		got, err := e.Observe.Logs(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, l := range got.Lines {
			size += len(l.Line)
		}
		if len(got.Lines) > api.MaxLogLines || size > api.MaxLogBytes {
			t.Fatalf("one call returned %d lines, %d bytes", len(got.Lines), size)
		}
		all = append(got.Lines, all...)
		if got.Cursor == "" {
			return all, calls
		}
		if calls > 50 {
			t.Fatal("paging does not end")
		}
		r.Cursor = got.Cursor
	}
}

func TestLogsPageBackWithinCaps(t *testing.T) {
	e := itest.New(t, "logs")
	logsApp(e)
	// The app wrote its lines before the health check passed, so they're all there.
	first, err := e.Observe.Logs(t.Context(), req(observe.LogsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(first.Lines); n == 0 || first.Lines[n-1].Line != "last line" || first.Cursor == "" {
		t.Fatalf("first page: %d lines ending %q, cursor %q", n, first.Lines[max(0, n-1)].Line, first.Cursor)
	}
	all, calls := pageAll(t, e, req(observe.LogsRequest{}))
	if len(all) != totalLines {
		t.Fatalf("paged %d lines in %d calls, want %d", len(all), calls, totalLines)
	}
	for i := range 2500 {
		if want := "line " + strconv.Itoa(i); all[i].Line != want || all[i].Service != "web" {
			t.Fatalf("line %d = %+v, want %q", i, all[i], want)
		}
	}
	for i := 1; i < len(all); i++ {
		if all[i].Time.Before(all[i-1].Time) {
			t.Fatalf("lines out of order at %d", i)
		}
	}

	// Long lines hit the 32 KB cap before the line cap.
	long, err := e.Observe.Logs(t.Context(), req(observe.LogsRequest{Grep: regexp.MustCompile(`^long `)}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(long.Lines); n < 25 || n > 32 || !strings.HasPrefix(long.Lines[n-1].Line, "long 99 ") || long.Cursor == "" {
		t.Errorf("long page: %d lines, cursor %q", n, long.Cursor)
	}
	allLong, _ := pageAll(t, e, req(observe.LogsRequest{Grep: regexp.MustCompile(`^long `)}))
	if len(allLong) != 100 {
		t.Errorf("paged %d long lines, want 100", len(allLong))
	}

	// --grep and --lines.
	hundreds, err := e.Observe.Logs(t.Context(), req(observe.LogsRequest{Grep: regexp.MustCompile(`^line [0-9]*00$`)}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range hundreds.Lines {
		got = append(got, l.Line)
	}
	var want []string
	for i := 100; i < 2500; i += 100 {
		want = append(want, "line "+strconv.Itoa(i))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") || hundreds.Cursor != "" {
		t.Errorf("grep = %v, cursor %q", got, hundreds.Cursor)
	}
	// A sparse grep finds a line 2500 lines back in one call.
	sparse, err := e.Observe.Logs(t.Context(), req(observe.LogsRequest{Grep: regexp.MustCompile(`^line (7|2400)$`)}))
	if err != nil || len(sparse.Lines) != 2 || sparse.Lines[0].Line != "line 7" || sparse.Cursor != "" {
		t.Errorf("sparse grep = %+v, %v", sparse, err)
	}
	three, err := e.Observe.Logs(t.Context(), req(observe.LogsRequest{Lines: 3}))
	if err != nil || len(three.Lines) != 3 || three.Lines[2].Line != "last line" {
		t.Errorf("lines=3: %+v, %v", three, err)
	}

	for name, r := range map[string]observe.LogsRequest{
		"unknown app":     {App: "nope", Env: "production"},
		"unknown service": req(observe.LogsRequest{Service: "worker"}),
	} {
		_, err := e.Observe.Logs(t.Context(), r)
		if apiErr, ok := errors.AsType[*api.Error](err); !ok || apiErr.Code != api.CodeNotFound {
			t.Errorf("%s: err = %v, want not_found", name, err)
		}
	}
}

func TestStatusShowsServicesAndDeploys(t *testing.T) {
	e := itest.New(t, "status")
	logsApp(e)
	broken := e.App("itest-broken", map[string]string{"Dockerfile": "FROM busybox:1.37\nRUN false\n"})
	if op, err := e.Deploy(broken); err != nil || op.State != api.OpFailed {
		t.Fatalf("broken deploy: %+v, %v", op, err)
	}

	byApp := func() map[string]api.AppStatus {
		t.Helper()
		start := time.Now()
		st, err := e.Observe.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("status took %s, want under 1s (C24)", d)
		}
		out := map[string]api.AppStatus{}
		for _, a := range st.Apps {
			out[a.App] = a
		}
		return out
	}
	apps := byApp()
	app := apps["itest-logs"]
	if app.Release == nil || app.Release.Seq != 1 || app.LastDeploy == nil || app.LastDeploy.State != api.OpSucceeded {
		t.Fatalf("app = %+v", app)
	}
	if len(app.Services) != 1 {
		t.Fatalf("services = %+v", app.Services)
	}
	web := app.Services[0]
	if web.Name != "web" || web.State != api.StateRunning || web.Health != api.HealthHealthy || !strings.HasPrefix(web.Image, "sha256:") {
		t.Errorf("web = %+v", web)
	}
	if len(web.URLs) != 1 || web.URLs[0].URL != "https://web.itest-logs.203-0-113-7.sslip.io" {
		t.Fatalf("urls = %+v", web.URLs)
	}
	// Caddy's local CA signed it: served, but not publicly trusted.
	if c := web.URLs[0].Cert; c.State != api.CertUntrusted || !strings.Contains(c.Issuer, "Caddy Local Authority") || c.ExpiresAt.IsZero() {
		t.Errorf("cert = %+v", c)
	}
	b := apps["itest-broken"]
	if b.Release != nil || len(b.Services) != 0 || b.LastDeploy == nil || b.LastDeploy.Error == nil || b.LastDeploy.Error.Code != api.CodeBuildFailed {
		t.Errorf("broken app = %+v", b)
	}

	// A stopped container shows as such, and unhealthy.
	cs := e.Containers("itest-logs")["web"]
	if _, err := e.MC.ContainerStop(t.Context(), cs[0].ID, client.ContainerStopOptions{}); err != nil {
		t.Fatal(err)
	}
	web = byApp()["itest-logs"].Services[0]
	if web.State != "exited" || web.Health != api.HealthUnhealthy {
		t.Errorf("stopped web = %+v", web)
	}
}

// tickStart writes a burst of lines, then one line every 0.2 s.
const tickStart = `httpd -p 8080 -h /www
long=$(head -c 1000 /dev/zero | tr '\0' 'x')
i=0
while [ $i -lt 100 ]; do echo "WORD-burst $i $long"; i=$((i+1)); done
i=0
while true; do echo "WORD $i"; i=$((i+1)); sleep 0.2; done
`

// follow collects one Follow's lines until stopped.
type follow struct {
	lines chan string
	stop  context.CancelFunc
	done  chan error
}

func startFollow(t *testing.T, e *itest.Env, lines int) *follow {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	f := &follow{lines: make(chan string, 10000), stop: cancel, done: make(chan error, 1)}
	go func() {
		f.done <- e.Observe.Follow(ctx, observe.LogsRequest{App: "itest-tick", Env: "production", Lines: lines}, func(l api.AppLogLine) error {
			f.lines <- l.Line
			return nil
		})
	}()
	return f
}

// until reads lines up to the first that starts with prefix and counts
// those starting with countPrefix on the way.
func (f *follow) until(t *testing.T, prefix, countPrefix string, within time.Duration) int {
	t.Helper()
	deadline := time.After(within)
	n := 0
	for {
		select {
		case l := <-f.lines:
			if strings.HasPrefix(l, countPrefix) {
				n++
			}
			if strings.HasPrefix(l, prefix) {
				return n
			}
		case <-deadline:
			t.Fatalf("no %q line within %s", prefix, within)
		}
	}
}

func TestFollowStreamsAcrossDeploysAndStops(t *testing.T) {
	e := itest.New(t, "follow")
	files := map[string]string{"Dockerfile": logsDockerfile, "start.sh": strings.ReplaceAll(tickStart, "WORD", "tick")}
	e.MustDeploy(e.App("itest-tick", files))

	// The backlog keeps the same budget as one logs call: 100 burst lines
	// of 1 KB exceed 32 KB before 200 lines.
	all := startFollow(t, e, 0)
	if n := all.until(t, "tick ", "tick-burst", 10*time.Second); n == 0 || n > api.MaxLogBytes/1000 {
		t.Errorf("backlog sent %d burst lines, want 1 to %d", n, api.MaxLogBytes/1000)
	}
	five := startFollow(t, e, 5)
	if n := five.until(t, "tick ", "tick", 10*time.Second); n > 6 {
		t.Errorf("--lines 5 backlog sent %d lines before the first live one", n-1)
	}

	// A redeploy swaps the container; both streams follow it, and the new
	// generation's backlog keeps --lines.
	files["start.sh"] = strings.ReplaceAll(tickStart, "WORD", "tock")
	e.MustDeploy(e.App("itest-tick", files))
	all.until(t, "tock ", "", 30*time.Second)
	if n := five.until(t, "tock ", "tock-burst", 30*time.Second); n > 5 {
		t.Errorf("--lines 5 sent %d of the new generation's burst", n)
	}

	// Interrupting ends Follow cleanly and promptly.
	for _, f := range []*follow{all, five} {
		f.stop()
		select {
		case err := <-f.done:
			if err != nil {
				t.Errorf("Follow returned %v after interrupt, want nil", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Follow did not return after its context ended")
		}
	}
}
