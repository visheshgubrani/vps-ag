package cli_test

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/cli"
)

const (
	testToken = "tok-0123456789abcdef"
	testPin   = "6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b"
)

func connString(host string) string {
	return api.Connection{Token: testToken, Host: host, Port: 7443, Pin: testPin}.String()
}

type run struct {
	code   int
	stdout string
	stderr string
}

func runCLI(t *testing.T, env cli.Env, stdin string, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	env.Stdin = strings.NewReader(stdin)
	env.Stdout = &out
	env.Stderr = &errOut
	code := cli.Run(t.Context(), args, env, nil)
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

func newEnv(t *testing.T) cli.Env {
	t.Helper()
	return cli.Env{ConfigDir: filepath.Join(t.TempDir(), "kajo")}
}

func decodeError(t *testing.T, s string) api.Error {
	t.Helper()
	var e api.Error
	if err := json.Unmarshal([]byte(s), &e, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("stdout is not a JSON error: %v\n%s", err, s)
	}
	return e
}

func TestJSONErrorsAndExitCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		code api.Code
		exit int
	}{
		{"unknown context", []string{"context", "use", "nope", "--json"}, api.CodeNotFound, api.ExitNotFound},
		{"unknown flag", []string{"--json", "context", "list", "--bogus"}, api.CodeMissingFlag, api.ExitUsage},
		{"unknown command", []string{"--json", "frobnicate"}, api.CodeMissingFlag, api.ExitUsage},
		{"malformed connection", []string{"context", "add", "kajo://x", "--json"}, api.CodeConnectInvalid, api.ExitUsage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := runCLI(t, newEnv(t), "", tc.args...)
			if r.code != tc.exit {
				t.Errorf("exit = %d, want %d", r.code, tc.exit)
			}
			e := decodeError(t, r.stdout)
			if e.Code != tc.code || e.Message == "" {
				t.Errorf("error = %+v, want code %s", e, tc.code)
			}
		})
	}
}

func TestHumanErrorGoesToStderr(t *testing.T) {
	t.Parallel()
	r := runCLI(t, newEnv(t), "", "context", "use", "nope")
	if r.code != api.ExitNotFound || r.stdout != "" || !strings.Contains(r.stderr, "(not_found)") {
		t.Errorf("got %+v", r)
	}
}

func TestMissingInputWithoutTTY(t *testing.T) {
	t.Parallel()
	env := newEnv(t)
	env.StdinTTY = false
	r := runCLI(t, env, "", "context", "add", "--json")
	e := decodeError(t, r.stdout)
	if r.code != api.ExitUsage || e.Code != api.CodeMissingFlag || len(e.Next) == 0 {
		t.Errorf("exit %d, error %+v", r.code, e)
	}
}

func TestMalformedConnectionMasksToken(t *testing.T) {
	t.Parallel()
	inputs := []string{
		"kajo://" + testToken + "@host:7443",
		"kajo://" + testToken + "@host:7443#sha256:zz",
		"http://" + testToken + "@host",
		testToken,
	}
	for _, in := range inputs {
		for _, args := range [][]string{{"context", "add", in}, {"context", "add", in, "--json"}} {
			r := runCLI(t, newEnv(t), "", args...)
			if r.code != api.ExitUsage {
				t.Errorf("%v: exit %d", args, r.code)
			}
			if strings.Contains(r.stdout+r.stderr, testToken) {
				t.Errorf("%v leaked the token:\n%s%s", args, r.stdout, r.stderr)
			}
		}
		env := newEnv(t)
		env.Connect = in
		r := runCLI(t, env, "", "context", "list", "--json")
		if e := decodeError(t, r.stdout); e.Code != api.CodeConnectInvalid || strings.Contains(r.stdout, testToken) {
			t.Errorf("KAJO_CONNECT %q: %+v", in, e)
		}
	}
}

type row struct {
	Name       string `json:"name"`
	Address    string `json:"address"`
	Current    bool   `json:"current"`
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
}

func listContexts(t *testing.T, env cli.Env) []row {
	t.Helper()
	r := runCLI(t, env, "", "context", "list", "--json")
	if r.code != 0 {
		t.Fatalf("context list: %+v", r)
	}
	if strings.Contains(r.stdout, testToken) {
		t.Fatalf("list leaked the token")
	}
	var rows []row
	if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestContextLifecycle(t *testing.T) {
	t.Parallel()
	env := newEnv(t)

	if r := runCLI(t, env, connString("203.0.113.7")+"\n", "context", "add", "-", "--name", "prod"); r.code != 0 {
		t.Fatalf("add from stdin: %+v", r)
	}
	if r := runCLI(t, env, "", "context", "add", connString("198.51.100.2")); r.code != 0 {
		t.Fatalf("add from arg: %+v", r)
	}
	st, err := os.Stat(filepath.Join(env.ConfigDir, "contexts.yaml"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("contexts file mode: %v %v", st, err)
	}

	want := []row{
		{Name: "prod", Address: "203.0.113.7:7443"},
		{Name: "198.51.100.2", Address: "198.51.100.2:7443", Current: true},
	}
	if diff := cmp.Diff(want, listContexts(t, env)); diff != "" {
		t.Errorf("after add (-want +got):\n%s", diff)
	}

	if r := runCLI(t, env, "", "context", "use", "prod"); r.code != 0 {
		t.Fatalf("use: %+v", r)
	}
	want[0].Current, want[1].Current = true, false
	if diff := cmp.Diff(want, listContexts(t, env)); diff != "" {
		t.Errorf("after use (-want +got):\n%s", diff)
	}

	override := env
	override.Connect = connString("192.0.2.9")
	got := listContexts(t, override)
	wantOverride := append([]row{{Name: "KAJO_CONNECT", Address: "192.0.2.9:7443", Current: true}}, want...)
	wantOverride[1].Current = false
	if diff := cmp.Diff(wantOverride, got); diff != "" {
		t.Errorf("KAJO_CONNECT should override (-want +got):\n%s", diff)
	}

	if r := runCLI(t, env, "", "context", "remove", "prod"); r.code != 0 {
		t.Fatalf("remove: %+v", r)
	}
	if rows := listContexts(t, env); len(rows) != 1 || rows[0].Current {
		t.Errorf("after remove: %+v", rows)
	}
}

func TestVersionJSON(t *testing.T) {
	t.Parallel()
	env := newEnv(t)
	// A selected server that can't be reached must not affect version.
	env.Connect = api.Connection{Token: testToken, Host: "127.0.0.1", Port: 1, Pin: testPin}.String()
	r := runCLI(t, env, "", "version", "--json")
	if r.code != 0 {
		t.Fatalf("version with an unreachable server: %+v", r)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &v, json.RejectUnknownMembers(true)); err != nil || v.Version == "" {
		t.Errorf("version --json = %q, %v", r.stdout, err)
	}
}
