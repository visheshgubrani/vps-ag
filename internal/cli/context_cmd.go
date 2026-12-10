package cli

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/visheshgubrani/kajo/internal/api"
)

type contextRow struct {
	Name       string `json:"name"`
	Address    string `json:"address"`
	Current    bool   `json:"current"`
	ServerID   string `json:"server_id,omitzero"`
	ServerName string `json:"server_name,omitzero"`
}

func (a *app) contextCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "context",
		Short: "Manage saved servers",
	}
	cmd.AddCommand(a.contextAddCommand(), a.contextListCommand(), a.contextUseCommand(), a.contextRemoveCommand())
	return cmd
}

func (a *app) contextAddCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "add <connection-string | ->",
		Short: "Save a server from a connection string (- reads it from stdin)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return api.Errorf(api.CodeMissingFlag, "missing <connection-string>").
					WithHint("pass the connection string, or - to read it from stdin").
					WithNext("kajo context add -")
			}
			raw := args[0]
			if raw == "-" {
				line, err := bufio.NewReader(a.env.Stdin).ReadString('\n')
				if err != nil && err != io.EOF {
					return fmt.Errorf("read stdin: %w", err)
				}
				raw = line
			}
			c, err := api.ParseConnection(raw)
			if err != nil {
				return err
			}
			if name == "" {
				name = c.Host
			}
			e := contextEntry{Name: name, Host: c.Host, Port: c.Port, Pin: c.Pin, Token: c.Token}
			if err := a.contexts.upsert(e); err != nil {
				return err
			}
			row := contextRow{Name: e.Name, Address: c.Address(), Current: true}
			return a.out.result(row, func(w io.Writer) {
				_, _ = fmt.Fprintf(w, "Saved context %q (%s) and made it current.\n", row.Name, row.Address)
			})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "context name (default: the host)")
	return cmd
}

func (a *app) contextListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List saved servers",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			doc, err := a.contexts.load()
			if err != nil {
				return err
			}
			cur, err := resolveTarget(a.env, a.contexts)
			if err != nil && !isCode(err, api.CodeNotFound) {
				return err
			}
			rows := make([]contextRow, 0, len(doc.Contexts)+1)
			if a.env.Connect != "" {
				rows = append(rows, contextRow{Name: cur.name, Address: cur.address(), Current: true})
			}
			for _, c := range doc.Contexts {
				rows = append(rows, contextRow{
					Name: c.Name, Address: c.target().address(), Current: a.env.Connect == "" && c.Name == cur.name,
					ServerID: c.ServerID, ServerName: c.ServerName,
				})
			}
			return a.out.result(rows, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				_, _ = fmt.Fprintln(tw, "CURRENT\tNAME\tADDRESS\tSERVER")
				for _, r := range rows {
					cur := ""
					if r.Current {
						cur = "*"
					}
					_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", cur, r.Name, r.Address, r.ServerName)
				}
				_ = tw.Flush()
			})
		},
	}
}

func (a *app) contextUseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "use <name>",
		Short: "Make a saved server current",
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return api.Errorf(api.CodeMissingFlag, "missing <name>").WithNext("kajo context list")
			}
			doc, err := a.contexts.load()
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(doc.Contexts, func(c contextEntry) bool { return c.Name == args[0] }) {
				return unknownContext(args[0])
			}
			doc.Current = args[0]
			if err := a.contexts.save(doc); err != nil {
				return err
			}
			return a.out.result(map[string]string{"current": args[0]}, func(w io.Writer) {
				_, _ = fmt.Fprintf(w, "Current context is %q.\n", args[0])
			})
		},
	}
}

func (a *app) contextRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Forget a saved server",
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return api.Errorf(api.CodeMissingFlag, "missing <name>").WithNext("kajo context list")
			}
			doc, err := a.contexts.load()
			if err != nil {
				return err
			}
			before := len(doc.Contexts)
			doc.Contexts = slices.DeleteFunc(doc.Contexts, func(c contextEntry) bool { return c.Name == args[0] })
			if len(doc.Contexts) == before {
				return unknownContext(args[0])
			}
			if doc.Current == args[0] {
				doc.Current = ""
			}
			if err := a.contexts.save(doc); err != nil {
				return err
			}
			return a.out.result(map[string]string{"removed": args[0]}, func(w io.Writer) {
				_, _ = fmt.Fprintf(w, "Removed context %q.\n", args[0])
			})
		},
	}
}

func unknownContext(name string) *api.Error {
	return api.Errorf(api.CodeNotFound, "no context named %q", strings.TrimSpace(name)).WithNext("kajo context list")
}

func (t target) address() string {
	return api.Connection{Host: t.host, Port: t.port}.Address()
}
