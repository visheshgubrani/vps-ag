package cli

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/visheshgubrani/kajo/internal/api"
)

// output owns everything the CLI prints. With --json, results and errors are
// single JSON documents on stdout and progress goes to stderr.
type output struct {
	json   bool
	stdout io.Writer
	stderr io.Writer
}

// result prints v as JSON, or calls human to print it for people.
func (o *output) result(v any, human func(w io.Writer)) error {
	if o.json {
		return json.MarshalWrite(o.stdout, v, jsontext.WithIndent("  "), jsontext.EscapeForHTML(false))
	}
	human(o.stdout)
	return nil
}

// fail prints err and returns its exit code. Errors that are not *api.Error
// are reported as internal.
func (o *output) fail(err error) int {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		apiErr = &api.Error{Code: api.CodeInternal, Message: err.Error()}
	}
	if o.json {
		_ = json.MarshalWrite(o.stdout, apiErr, jsontext.WithIndent("  "), jsontext.EscapeForHTML(false))
		_, _ = io.WriteString(o.stdout, "\n")
		return apiErr.Code.ExitCode()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "error: %s (%s)\n", apiErr.Message, apiErr.Code)
	for _, f := range apiErr.Findings {
		fmt.Fprintf(&b, "  - %s (%s)\n", f.Message, f.Code)
	}
	if apiErr.Hint != "" {
		fmt.Fprintf(&b, "hint: %s\n", apiErr.Hint)
	}
	for _, n := range apiErr.Next {
		fmt.Fprintf(&b, "next: %s\n", n)
	}
	_, _ = io.WriteString(o.stderr, b.String())
	return apiErr.Code.ExitCode()
}

func isCode(err error, code api.Code) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.Code == code
}
