// Package cli owns the kajo command line: verbs, flags, output, errors and exit codes.
package cli

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/visheshgubrani/kajo/internal/api"
)

// DaemonFunc runs the daemon until ctx ends. The binary's main passes it in,
// because nothing imports the daemon package.
type DaemonFunc func(ctx context.Context) error

// app is the state shared by every command of one CLI run.
type app struct {
	env      Env
	out      *output
	contexts contextStore
	daemon   DaemonFunc
}

// Run executes the CLI with args and returns the process exit code.
func Run(ctx context.Context, args []string, env Env, daemon DaemonFunc) int {
	a := &app{
		env:      env,
		out:      &output{stdout: env.Stdout, stderr: env.Stderr},
		contexts: contextStore{dir: env.ConfigDir},
		daemon:   daemon,
	}
	root := a.rootCommand()
	root.SetArgs(args)
	root.SetIn(env.Stdin)
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	// The flag must be known before cobra parses, so errors in parsing are
	// already printed in the requested format.
	a.out.json = hasJSONFlag(args)
	if err := root.ExecuteContext(ctx); err != nil {
		return a.out.fail(usageError(err))
	}
	return api.ExitOK
}

func hasJSONFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--json" || a == "--json=true" {
			return true
		}
	}
	return false
}

// usageError turns cobra's own parse errors into missing_flag.
func usageError(err error) error {
	if _, ok := errors.AsType[*api.Error](err); ok {
		return err
	}
	msg := err.Error()
	for _, p := range []string{"unknown flag", "unknown shorthand", "unknown command", "flag needs an argument", "accepts ", "requires at least", "invalid argument", "required flag"} {
		if strings.Contains(msg, p) {
			return api.Errorf(api.CodeMissingFlag, "%s", msg).WithHint("run with --help to see the flags")
		}
	}
	return err
}

func (a *app) rootCommand() *cobra.Command {
	var jsonOut bool
	root := &cobra.Command{
		Use:           "kajo",
		Short:         "Deploy Docker apps to your own servers",
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRun: func(*cobra.Command, []string) {
			a.out.json = jsonOut
		},
	}
	root.PersistentFlags().BoolVar(&jsonOut, "json", false, "print results and errors as JSON")
	root.CompletionOptions.HiddenDefaultCmd = true
	root.AddCommand(a.versionCommand(), a.contextCommand(), a.deployCommand(), a.statusCommand(), a.logsCommand(), a.serverCommand(), a.daemonCommand())
	return root
}

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the CLI version",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			v := struct {
				Version string `json:"version"`
			}{api.Version()}
			return a.out.result(v, func(w io.Writer) { _, _ = io.WriteString(w, v.Version+"\n") })
		},
	}
}

func (a *app) daemonCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "daemon",
		Short:  "Run the kajo daemon (started by systemd on a server)",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.daemon == nil {
				return api.Errorf(api.CodeInternal, "this binary has no daemon")
			}
			return a.daemon(cmd.Context())
		},
	}
}
