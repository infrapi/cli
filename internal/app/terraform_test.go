package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goRecorder records the go commands run, as the + line prints them, and
// adds the tool to go.mod as go get -tool would.
type goRecorder struct {
	cmds []string
	fail string
}

func (g *goRecorder) run(_ context.Context, dir string, _ io.Writer, args ...string) error {
	cmd := strings.Join(args, " ")
	g.cmds = append(g.cmds, cmd)
	if g.fail != "" && strings.HasPrefix(cmd, g.fail) {
		return errors.New("failed")
	}
	if strings.HasPrefix(cmd, "get -tool ") {
		f, err := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0o600) //#nosec G304 -- the test's project
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = f.WriteString("\ntool " + GeneratorModule + "\n")
		return err
	}
	return nil
}

// --terraform writes the provider's files once, pins the generator as a
// tool once, generates its definitions and tidies; app generate then
// generates them again, alone.
func TestAddTerraform(t *testing.T) {
	ctx := context.Background()
	root := newProject(t, Options{Name: "compute", Module: "github.com/acme/compute"})
	if _, err := Add(root, Resource{Name: "vm"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(root, "api", "compute-v1.yaml")), "x-infrapi-terraform: {stable: true}") {
		t.Error("created_at is not stable")
	}
	if HasTerraform(root) {
		t.Fatal("a provider before --terraform")
	}
	g := &goRecorder{}
	written, err := AddTerraform(ctx, root, g.run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := ".goreleaser.terraform.yaml cmd/terraform-provider-compute/main.go internal/terraform/provider.go terraform-registry-manifest.json .github/workflows/ci.yml"; strings.Join(written, " ") != want {
		t.Errorf("written %v, want %s", written, want)
	}
	want := []string{
		"get -tool github.com/infrapi/terraform-provider-generator@" + GeneratorVersion,
		"tool terraform-provider-generator -package terraform -o internal/terraform/zz_generated.go api/compute-v1.yaml",
		"mod tidy",
	}
	if strings.Join(g.cmds, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran\n%s\nwant\n%s", strings.Join(g.cmds, "\n"), strings.Join(want, "\n"))
	}
	if !HasTerraform(root) {
		t.Error("no provider after --terraform")
	}
	parses(t, root)
	main := read(t, filepath.Join(root, "cmd", "terraform-provider-compute", "main.go"))
	for _, s := range []string{`"github.com/acme/compute/internal/terraform"`, `"registry.opentofu.org/acme/compute"`} {
		if !strings.Contains(main, s) {
			t.Errorf("main.go has no %s", s)
		}
	}
	ci := read(t, filepath.Join(root, ".github", "workflows", "ci.yml"))
	if !strings.Contains(ci, "      binary: compute\n      terraform-provider: true") {
		t.Errorf("ci.yml:\n%s", ci)
	}
	gr := read(t, filepath.Join(root, ".goreleaser.terraform.yaml"))
	for _, s := range []string{"project_name: terraform-provider-compute", "main: ./cmd/terraform-provider-compute", "mode: append", "{{ .Env.GPG_FINGERPRINT }}", "_SHA256SUMS"} {
		if !strings.Contains(gr, s) {
			t.Errorf(".goreleaser.terraform.yaml has no %s", s)
		}
	}
	if strings.Contains(gr, "gitlab_urls") {
		t.Error("a GitHub project's release has gitlab_urls")
	}
	p := read(t, filepath.Join(root, "internal", "terraform", "provider.go"))
	for _, s := range []string{`Name:        "compute"`, `Product:     "Compute"`, `Env:         "COMPUTE"`, "/apis/compute.infrapi.io/", "Roots:       apiRoots"} {
		if !strings.Contains(p, s) {
			t.Errorf("provider.go has no %s", s)
		}
	}

	// the project's own changes are kept, the tool not added again
	mine := filepath.Join(root, "internal", "terraform", "provider.go")
	if err := os.WriteFile(mine, []byte("package terraform // mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g = &goRecorder{}
	if written, err = AddTerraform(ctx, root, g.run, io.Discard); err != nil || len(written) != 0 {
		t.Errorf("again: %v, %v", written, err)
	}
	if read(t, mine) != "package terraform // mine\n" {
		t.Error("provider.go written again")
	}
	if len(g.cmds) != 2 || strings.HasPrefix(g.cmds[0], "get") {
		t.Errorf("again, ran %v", g.cmds)
	}

	g = &goRecorder{}
	if err := GenerateTerraform(ctx, root, g.run, io.Discard); err != nil || len(g.cmds) != 1 {
		t.Errorf("generate: %v, %v", g.cmds, err)
	}
}

func TestAddTerraform_fails(t *testing.T) {
	ctx := context.Background()
	if _, err := AddTerraform(ctx, t.TempDir(), (&goRecorder{}).run, io.Discard); err == nil {
		t.Error("no project: no error")
	}
	if err := GenerateTerraform(ctx, t.TempDir(), (&goRecorder{}).run, io.Discard); err == nil {
		t.Error("no contracts: no error")
	}
	for _, fail := range []string{"get", "tool", "mod"} {
		root := newProject(t, Options{Name: "compute"})
		if _, err := AddTerraform(ctx, root, (&goRecorder{fail: fail}).run, io.Discard); err == nil {
			t.Errorf("go %s failing: no error", fail)
		}
	}
}

// A GitLab project's CI gets the input in its include, its release
// gitlab_urls; a project without a CI, nothing; a CI without the binary's
// input is an error saying what to add.
func TestAddTerraform_ci(t *testing.T) {
	ctx := context.Background()
	root := newProject(t, Options{Name: "compute", CI: CIGitLab})
	if _, err := AddTerraform(ctx, root, (&goRecorder{}).run, io.Discard); err != nil {
		t.Fatal(err)
	}
	if ci := read(t, filepath.Join(root, ".gitlab-ci.yml")); !strings.Contains(ci, "      binary: compute\n      terraform-provider: true") {
		t.Errorf(".gitlab-ci.yml:\n%s", ci)
	}
	if !strings.Contains(read(t, filepath.Join(root, ".goreleaser.terraform.yaml")), "use_job_token: true") {
		t.Error("a GitLab project's release has no gitlab_urls")
	}
	before := read(t, filepath.Join(root, ".gitlab-ci.yml"))
	if _, err := releaseProvider(root); err != nil || read(t, filepath.Join(root, ".gitlab-ci.yml")) != before {
		t.Errorf("the input set twice: %v", err)
	}

	root = newProject(t, Options{Name: "compute", CI: CINone})
	written, err := AddTerraform(ctx, root, (&goRecorder{}).run, io.Discard)
	if err != nil || strings.Contains(strings.Join(written, " "), "ci") {
		t.Errorf("no CI: %v, %v", written, err)
	}

	root = newProject(t, Options{Name: "compute"})
	ci := filepath.Join(root, ".github", "workflows", "ci.yml")
	if err := os.WriteFile(ci, []byte("jobs: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AddTerraform(ctx, root, (&goRecorder{}).run, io.Discard); err == nil || !strings.Contains(err.Error(), "add terraform-provider: true") {
		t.Errorf("a CI without binary: %v", err)
	}
}

func TestRegistryNamespace(t *testing.T) {
	for module, want := range map[string]string{
		"github.com/acme/compute": "acme", "gitlab.example.org/team/compute": "team", "example.com/compute": "example", "compute": "example",
	} {
		if got := registryNamespace(module); got != want {
			t.Errorf("%s: %s, want %s", module, got, want)
		}
	}
}

// RunGo runs go, printing the command first.
func TestRunGo(t *testing.T) {
	var out strings.Builder
	if err := RunGo(context.Background(), t.TempDir(), &out, "version"); err != nil {
		t.Skip("no go:", err)
	}
	if !strings.HasPrefix(out.String(), "+ go version\ngo version") {
		t.Errorf("output %q", out.String())
	}
	if err := RunGo(context.Background(), t.TempDir(), io.Discard, "no-such-command"); err == nil {
		t.Error("a failing go: no error")
	}
}
