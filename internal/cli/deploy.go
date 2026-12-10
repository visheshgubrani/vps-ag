package cli

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/visheshgubrani/kajo/internal/api"
)

// deployResult is the --json output of a successful deploy.
type deployResult struct {
	OpID      string   `json:"op_id"`
	App       string   `json:"app"`
	Env       string   `json:"env"`
	ReleaseID string   `json:"release_id"`
	URLs      []string `json:"urls"`
}

func (a *app) deployCommand() *cobra.Command {
	var dir, publicIP string
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Build and deploy the app in the current directory",
		Long: "Uploads the directory holding kajo.yaml (the files git would track, minus .dockerignore matches),\n" +
			"builds it on the server, starts the new containers, waits for their health checks,\n" +
			"switches traffic to them and removes the previous ones. Progress goes to stderr.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.deploy(cmd.Context(), dir, publicIP)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", ".", "directory holding kajo.yaml")
	cmd.Flags().StringVar(&publicIP, "public-ip", "", "the server's public IPv4, for sslip.io URLs (default: the address the CLI reaches)")
	return cmd
}

func (a *app) deploy(ctx context.Context, dir, publicIP string) error {
	raw, err := os.ReadFile(filepath.Join(dir, api.ManifestFile)) //nolint:gosec // the user's own app directory
	if errors.Is(err, fs.ErrNotExist) {
		return api.Errorf(api.CodeManifestMissing, "no %s in %s", api.ManifestFile, dir).
			WithHint("run kajo deploy in the app's directory, or create kajo.yaml; see examples/hello/kajo.yaml")
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", api.ManifestFile, err)
	}
	m, err := api.ParseManifest(raw)
	if err != nil {
		return err
	}
	t, err := resolveTarget(a.env, a.contexts)
	if err != nil {
		return err
	}
	files, err := sourceFiles(ctx, dir, m)
	if err != nil {
		return err
	}
	if publicIP == "" {
		publicIP = reachedIPv4(ctx, t.host)
	}
	c := newAPIClient(t)
	a.progress("uploading %d files from %s to %s", len(files), dir, t.name)

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		pw.CloseWithError(writeDeployBody(mw, raw, gitHEAD(ctx, dir), publicIP, dir, files))
	}()
	path := "/v1/apps/" + m.App + "/envs/production/deploys"
	resp, err := c.do(ctx, http.MethodPost, path, pr, mw.FormDataContentType())
	_ = pr.Close()
	if err != nil {
		return err
	}
	var accepted api.DeployAccepted
	err = json.UnmarshalRead(resp.Body, &accepted)
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("decode deploy response: %w", err)
	}
	a.progress("deploying %s (operation %s)", m.App, accepted.OpID)

	op, err := a.followOp(ctx, c, accepted.OpID)
	if err != nil {
		return err
	}
	if op.State != api.OpSucceeded {
		if op.Error != nil {
			return op.Error
		}
		return api.Errorf(api.CodeInternal, "operation %s ended %s", op.ID, op.State)
	}
	res := deployResult{OpID: op.ID, App: m.App, Env: "production", ReleaseID: op.ReleaseID, URLs: []string{}}
	if op.Result != nil {
		res.URLs = op.Result.URLs
	}
	return a.out.result(res, func(w io.Writer) {
		_, _ = fmt.Fprintf(w, "deployed %s\n", m.App)
		for _, u := range res.URLs {
			_, _ = fmt.Fprintf(w, "  %s\n", u)
		}
	})
}

func writeDeployBody(mw *multipart.Writer, manifest []byte, gitSHA, publicIP, dir string, files []string) error {
	for _, f := range []struct {
		name  string
		value []byte
	}{{"manifest", manifest}, {"git_sha", []byte(gitSHA)}, {"public_ip", []byte(publicIP)}} {
		if err := mw.WriteField(f.name, string(f.value)); err != nil {
			return err
		}
	}
	w, err := mw.CreateFormFile("source", "source.tar.gz")
	if err != nil {
		return err
	}
	if err := writeSource(w, dir, files); err != nil {
		return err
	}
	return mw.Close()
}

// reachedIPv4 is the IPv4 the CLI reaches host at, or "" if none.
func reachedIPv4(ctx context.Context, host string) string {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return ""
	}
	return ips[0].Unmap().String()
}

// progress writes a progress line to stderr, in every output mode.
func (a *app) progress(format string, args ...any) {
	_, _ = fmt.Fprintf(a.out.stderr, format+"\n", args...)
}

// followOp streams an operation's log to stderr and returns its final state.
func (a *app) followOp(ctx context.Context, c *apiClient, id string) (api.Operation, error) {
	resp, err := c.do(ctx, http.MethodGet, "/v1/ops/"+id+"/events", nil, "")
	if err != nil {
		return api.Operation{}, err
	}
	defer resp.Body.Close()
	var final *api.Operation
	err = readSSE(resp.Body, func(event string, data []byte) error {
		switch event {
		case api.EventLog:
			var l api.LogLine
			if err := json.Unmarshal(data, &l); err != nil {
				return fmt.Errorf("decode log event: %w", err)
			}
			a.progress("%s", l.Line)
		case api.EventEnd:
			var op api.Operation
			if err := json.Unmarshal(data, &op); err != nil {
				return fmt.Errorf("decode end event: %w", err)
			}
			final = &op
			return errStopSSE
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopSSE) {
		if ctx.Err() != nil {
			return api.Operation{}, ctx.Err()
		}
		return api.Operation{}, api.Errorf(api.CodeAPIUnreachable, "lost the connection while following operation %s", id).
			WithHint("the deploy continues on the server").WithNext("kajo status")
	}
	if final == nil {
		return api.Operation{}, api.Errorf(api.CodeAPIUnreachable, "the event stream of operation %s ended early", id).
			WithHint("the deploy continues on the server").WithNext("kajo status")
	}
	return *final, nil
}

var errStopSSE = errors.New("stop")

// readSSE calls fn for each Server-Sent Event in r until r ends or fn
// returns an error.
func readSSE(r io.Reader, fn func(event string, data []byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var event string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event != "" || len(data) > 0 {
				if err := fn(event, []byte(strings.Join(data, "\n"))); err != nil {
					return err
				}
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
