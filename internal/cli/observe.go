package cli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/visheshgubrani/kajo/internal/api"
)

// timeLayout is RFC 3339 in UTC with milliseconds.
const timeLayout = "2006-01-02T15:04:05.000Z07:00"

func (a *app) client() (*apiClient, error) {
	t, err := resolveTarget(a.env, a.contexts)
	if err != nil {
		return nil, err
	}
	return newAPIClient(t), nil
}

func (a *app) statusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status [app]",
		Short: "Show every app's services, health, release, URLs and last deploy",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var st api.AppsStatus
			if err := c.getJSON(cmd.Context(), "/v1/apps", &st); err != nil {
				return err
			}
			if len(args) == 1 {
				kept := st.Apps[:0]
				for _, s := range st.Apps {
					if s.App == args[0] {
						kept = append(kept, s)
					}
				}
				if len(kept) == 0 {
					return api.Errorf(api.CodeNotFound, "no app %s", args[0]).WithNext("kajo status")
				}
				st.Apps = kept
			}
			return a.out.result(st, func(w io.Writer) { printStatus(w, st) })
		},
	}
}

func printStatus(w io.Writer, st api.AppsStatus) {
	if len(st.Apps) == 0 {
		_, _ = io.WriteString(w, "no apps yet; run kajo deploy in an app's directory\n")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "APP\tSERVICE\tSTATE\tHEALTH\tRELEASE\tURL\tCERT\tLAST DEPLOY")
	for _, s := range st.Apps {
		last := "-"
		if d := s.LastDeploy; d != nil {
			at := d.FinishedAt
			if at.IsZero() {
				at = d.StartedAt
			}
			last = string(d.State) + " " + at.UTC().Format(time.RFC3339)
			if d.Error != nil {
				last += " (" + string(d.Error.Code) + ")"
			}
		}
		if len(s.Services) == 0 {
			_, _ = fmt.Fprintf(tw, "%s\t-\t-\t-\t-\t-\t-\t%s\n", s.App, last)
			continue
		}
		for _, svc := range s.Services {
			rel := "-"
			if s.Release != nil {
				rel = "#" + strconv.Itoa(s.Release.Seq) + " " + shortDigest(svc.Image)
			}
			health := svc.Health
			if svc.HealthDetail != "" && svc.Health != api.HealthHealthy {
				health += ": " + svc.HealthDetail
			}
			urlCol, certCol := "-", "-"
			if len(svc.URLs) > 0 {
				urlCol, certCol = svc.URLs[0].URL, certText(svc.URLs[0].Cert)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.App, svc.Name, svc.State, health, rel, urlCol, certCol, last)
			for _, u := range svc.URLs[min(1, len(svc.URLs)):] {
				_, _ = fmt.Fprintf(tw, "\t\t\t\t\t%s\t%s\t\n", u.URL, certText(u.Cert))
			}
		}
	}
	_ = tw.Flush()
}

func shortDigest(d string) string {
	if h, ok := strings.CutPrefix(d, "sha256:"); ok && len(h) >= 12 {
		return "sha256:" + h[:12]
	}
	return d
}

func certText(c api.CertStatus) string {
	if c.State == api.CertValid && !c.ExpiresAt.IsZero() {
		return "valid until " + c.ExpiresAt.UTC().Format(time.DateOnly)
	}
	return c.State
}

func (a *app) logsCommand() *cobra.Command {
	var service, since, grep, cursor string
	var lines int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <app>",
		Short: "Show an app's container logs",
		Long: fmt.Sprintf("Returns at most %d lines or %d KB per call, newest last. When older lines exist,\n"+
			"the answer includes a cursor: pass it with --cursor to page back. --follow streams new lines until interrupted.",
			api.MaxLogLines, api.MaxLogBytes>>10),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if lines < 1 || lines > api.MaxLogLines {
				return api.Errorf(api.CodeMissingFlag, "--lines must be from 1 to %d", api.MaxLogLines)
			}
			if grep != "" {
				if _, err := regexp.Compile(grep); err != nil {
					return api.Errorf(api.CodeMissingFlag, "invalid --grep pattern: %v", err)
				}
			}
			if follow && cursor != "" {
				return api.Errorf(api.CodeMissingFlag, "--cursor and --follow can't be combined")
			}
			q := url.Values{}
			for k, v := range map[string]string{"service": service, "since": since, "grep": grep, "cursor": cursor} {
				if v != "" {
					q.Set(k, v)
				}
			}
			q.Set("lines", strconv.Itoa(lines))
			c, err := a.client()
			if err != nil {
				return err
			}
			path := "/v1/apps/" + url.PathEscape(args[0]) + "/envs/production/logs"
			if follow {
				q.Set("follow", "true")
				return a.followLogs(cmd.Context(), c, path+"?"+q.Encode())
			}
			var logs api.AppLogs
			if err := c.getJSON(cmd.Context(), path+"?"+q.Encode(), &logs); err != nil {
				return err
			}
			return a.out.result(logs, func(w io.Writer) {
				for _, l := range logs.Lines {
					printLogLine(w, l)
				}
				if logs.Cursor != "" {
					a.progress("older lines: kajo logs %s --cursor %s", args[0], logs.Cursor)
				}
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&service, "service", "", "only this service")
	f.StringVar(&since, "since", "", "only lines newer than a duration (15m, 2h) or an RFC 3339 time")
	f.StringVar(&grep, "grep", "", "only lines matching this regular expression (RE2 syntax)")
	f.IntVar(&lines, "lines", api.MaxLogLines, fmt.Sprintf("how many lines, at most %d", api.MaxLogLines))
	f.StringVar(&cursor, "cursor", "", "page back from a cursor an earlier call returned")
	f.BoolVar(&follow, "follow", false, "stream new lines until interrupted")
	return cmd
}

func printLogLine(w io.Writer, l api.AppLogLine) {
	_, _ = fmt.Fprintf(w, "%s %s | %s\n", l.Time.UTC().Format(timeLayout), l.Service, l.Line)
}

// followLogs streams lines until the user interrupts, which is a clean exit.
// With --json each line is one JSON object (NDJSON) on stdout.
func (a *app) followLogs(ctx context.Context, c *apiClient, path string) error {
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	// handled marks errors of our own (decoding, writing), which are not
	// the stream ending.
	var handled error
	err = readSSE(resp.Body, func(event string, data []byte) error {
		if event != api.EventAppLog {
			return nil
		}
		var l api.AppLogLine
		if err := json.Unmarshal(data, &l); err != nil {
			handled = fmt.Errorf("decode log line: %w", err)
			return handled
		}
		if err := a.writeLogLine(l); err != nil {
			handled = fmt.Errorf("write log line: %w", err)
			return handled
		}
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return nil
	case handled != nil:
		return handled
	}
	// The daemon never ends a follow on its own; an end means it stopped.
	return api.Errorf(api.CodeAPIUnreachable, "the log stream ended (%v)", err).WithHint("run the command again to resume")
}

// writeLogLine prints one followed line: NDJSON with --json, else text.
func (a *app) writeLogLine(l api.AppLogLine) error {
	if !a.out.json {
		_, err := fmt.Fprintf(a.out.stdout, "%s %s | %s\n", l.Time.UTC().Format(timeLayout), l.Service, l.Line)
		return err
	}
	if err := json.MarshalWrite(a.out.stdout, l, jsontext.EscapeForHTML(false)); err != nil {
		return err
	}
	_, err := io.WriteString(a.out.stdout, "\n")
	return err
}
