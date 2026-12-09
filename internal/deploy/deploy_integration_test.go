//go:build integration

package deploy_test

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/itest"
)

func TestDeployExampleHello(t *testing.T) {
	e := itest.New(t, "hello")
	dir := e.App("hello", map[string]string{})
	op := e.MustDeploy(dir)
	host := "web.hello.203-0-113-7.sslip.io"
	if op.Result == nil || len(op.Result.URLs) != 1 || op.Result.URLs[0] != "https://"+host {
		t.Fatalf("result = %+v", op.Result)
	}
	e.Expect(host, "hello from kajo")
	r := e.Release(op.ReleaseID)
	if r.State != api.ReleaseHealthy || r.Seq != 1 || r.GitSHA != "abc123" || !strings.HasPrefix(r.Images["web"], "sha256:") {
		t.Errorf("release = %+v", r)
	}
	if !strings.Contains(r.Config, `"default_sslip"`) {
		t.Errorf("release config lacks the resolved host: %s", r.Config)
	}
	first := e.Containers("hello")["web"]

	// A second deploy replaces the container and removes the previous one.
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("hello again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	op2 := e.MustDeploy(dir)
	e.Expect(host, "hello again")
	if r2 := e.Release(op2.ReleaseID); r2.Seq != 2 {
		t.Errorf("second release seq = %d", r2.Seq)
	}
	now := e.Containers("hello")["web"]
	if len(now) != 1 || len(first) != 1 || now[0].ID == first[0].ID {
		t.Errorf("containers before %v, after %v; want one new container", first, now)
	}
}

func TestFailedBuildKeepsServing(t *testing.T) {
	e := itest.New(t, "buildfail")
	dir := e.App("itest-buildfail", map[string]string{})
	e.MustDeploy(dir)
	host := "web.itest-buildfail.203-0-113-7.sslip.io"
	e.Expect(host, "hello from kajo")
	before := e.Containers("itest-buildfail")

	broken := "FROM busybox:1.37\nRUN echo kajo-build-marker && false\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	op, err := e.Deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != api.OpFailed || op.Error == nil || op.Error.Code != api.CodeBuildFailed {
		t.Fatalf("op = %+v, want build_failed", op)
	}
	if !strings.Contains(op.Error.Message, "kajo-build-marker") {
		t.Errorf("error lacks the build log tail: %s", op.Error.Message)
	}
	if op.ReleaseID != "" {
		t.Errorf("a failed build recorded release %s", op.ReleaseID)
	}
	e.Expect(host, "hello from kajo")
	if after := e.Containers("itest-buildfail"); len(after["web"]) != 1 || after["web"][0].ID != before["web"][0].ID {
		t.Errorf("containers changed: before %v, after %v", before, after)
	}
}

const twoServices = `version: 1
app: itest-two
services:
  web:
    port: 8080
    memory: 64M
  api:
    build: {dockerfile: Dockerfile.api}
    port: %d
    memory: 64M
    health: {timeout: 3s}
`

const apiDockerfile = `FROM busybox:1.37
RUN mkdir /www && echo api > /www/index.html
CMD ["sh", "-c", "echo kajo-api-starting; exec httpd -f -p 9090 -h /www"]
`

func TestFailedHealthCheckKeepsServing(t *testing.T) {
	e := itest.New(t, "health")
	dir := e.App("itest-two", map[string]string{"kajo.yaml": fmt.Sprintf(twoServices, 9090), "Dockerfile.api": apiDockerfile})
	good := e.MustDeploy(dir)
	e.Expect("web.itest-two.203-0-113-7.sslip.io", "hello from kajo")
	e.Expect("api.itest-two.203-0-113-7.sslip.io", "api")
	before := e.Containers("itest-two")

	// The api now claims a port it doesn't listen on.
	if err := os.WriteFile(filepath.Join(dir, "kajo.yaml"), []byte(fmt.Sprintf(twoServices, 9091)), 0o600); err != nil {
		t.Fatal(err)
	}
	op, err := e.Deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != api.OpFailed || op.Error == nil || op.Error.Code != api.CodeHealthCheckFailed {
		t.Fatalf("op = %+v, want health_check_failed", op)
	}
	if !strings.Contains(op.Error.Message, "kajo-api-starting") || !strings.Contains(op.Error.Message, "api") {
		t.Errorf("error lacks the container log tail: %s", op.Error.Message)
	}
	if r := e.Release(op.ReleaseID); r.State != api.ReleaseFailed {
		t.Errorf("release state = %s, want failed", r.State)
	}
	envRow, err := e.St.Env(t.Context(), "itest-two", "production")
	if err != nil {
		t.Fatal(err)
	}
	if envRow.CurrentReleaseID != good.ReleaseID || envRow.ActiveOpID != good.ID {
		t.Errorf("environment switched: %+v", envRow)
	}
	e.Expect("web.itest-two.203-0-113-7.sslip.io", "hello from kajo")
	e.Expect("api.itest-two.203-0-113-7.sslip.io", "api")
	after := e.Containers("itest-two")
	for _, svc := range []string{"web", "api"} {
		if len(after[svc]) != 1 || after[svc][0].ID != before[svc][0].ID {
			t.Errorf("%s containers: before %v, after %v", svc, before[svc], after[svc])
		}
	}
}

func TestSecondAppCannotTakeDomain(t *testing.T) {
	e := itest.New(t, "domain")
	withDomain := func(app string) string {
		return "version: 1\napp: " + app + "\nservices:\n  web:\n    port: 8080\n    memory: 64M\n    domains: [shared.kajo.test]\n"
	}
	first := e.App("itest-dom-a", map[string]string{"kajo.yaml": withDomain("itest-dom-a")})
	e.MustDeploy(first)
	e.Expect("shared.kajo.test", "hello from kajo")

	second := e.App("itest-dom-b", map[string]string{"kajo.yaml": withDomain("itest-dom-b")})
	_, err := e.Deploy(second)
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok || apiErr.Code != api.CodeDomainTaken || !strings.Contains(apiErr.Message, "itest-dom-a") {
		t.Fatalf("err = %v, want domain_taken naming itest-dom-a", err)
	}
	if cs := e.Containers("itest-dom-b"); len(cs) != 0 {
		t.Errorf("the rejected app started containers: %v", cs)
	}
}

// TestBuildOOM needs root, to set memory.max on the build slice.
func TestBuildOOM(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to set the build slice's memory.max")
	}
	slice := "kajo-itest-build.slice"
	cg := filepath.Join("/sys/fs/cgroup", slice)
	if err := os.MkdirAll(cg, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(cg) })
	if err := os.WriteFile(filepath.Join(cg, "memory.max"), []byte("67108864"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := itest.New(t, "oom")
	e.Deployer = deploy.New(deploy.Config{
		Store: e.St, Runner: e.Runner, Docker: e.DK, Caddy: nil, Logger: slog.New(slog.DiscardHandler),
		WorkDir: t.TempDir(), BuildCgroupParent: slice,
	})
	dir := e.App("itest-oom", map[string]string{
		"Dockerfile": "FROM busybox:1.37\nRUN dd if=/dev/zero of=/dev/null bs=256M count=1\n",
	})
	op, err := e.Deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.Error == nil || op.Error.Code != api.CodeBuildOOM {
		t.Fatalf("op = %+v, want build_oom", op)
	}
}
