package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// app provider writes terraform-provider-<name> beside the project: the
// contracts copied, its module the API's sibling, its CI signing its
// release; then it generates, tidies and writes the docs.
func TestNewProvider(t *testing.T) {
	ctx := context.Background()
	root := newProject(t, Options{Name: "compute", Module: "github.com/acme/compute"})
	if _, err := Add(root, Resource{Name: "vm"}); err != nil {
		t.Fatal(err)
	}
	g := &goRecorder{}
	dir, err := NewProvider(ctx, root, ProviderOptions{}, g.run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(filepath.Dir(root), "terraform-provider-compute") {
		t.Errorf("dir %s", dir)
	}
	want := []string{
		"get -tool github.com/infrapi/terraform-provider-generator@" + GeneratorVersion,
		"tool terraform-provider-generator -package provider -o internal/provider/zz_generated.go api/compute-v1.yaml",
		"mod tidy",
		"run ./internal/cmd/docs",
	}
	if strings.Join(g.cmds, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran\n%s", strings.Join(g.cmds, "\n"))
	}
	parses(t, dir)
	if read(t, filepath.Join(dir, "api", "compute-v1.yaml")) != read(t, filepath.Join(root, "api", "compute-v1.yaml")) {
		t.Error("the contract is not copied")
	}
	for rel, wants := range map[string][]string{
		"go.mod":                           {"module github.com/acme/terraform-provider-compute\n", "go " + GoVersion},
		"main.go":                          {`"github.com/acme/terraform-provider-compute/internal/provider"`, `"registry.opentofu.org/acme/compute"`},
		"generate.go":                      {"-o internal/provider/zz_generated.go api/compute-v1.yaml\n", "go run ./internal/cmd/docs"},
		"internal/provider/provider.go":    {`Name:        "compute"`, `Env:         "COMPUTE"`},
		".github/workflows/ci.yml":         {"binary: terraform-provider-compute", "main: .", "gpg-sign: true", "infrapi/ci/.github/workflows/go.yml@" + CIRef},
		".goreleaser.yaml":                 {"project_name: terraform-provider-compute", "{{ .Env.GPG_FINGERPRINT }}", "_SHA256SUMS"},
		"Makefile":                         {"API ?= ../compute\n", "cp $(API)/api/*.yaml api/"},
		"README.md":                        {`source = "acme/compute"`, "opentofu/registry"},
		"examples/provider/provider.tf":    {`provider "compute"`},
		"terraform-registry-manifest.json": {`"6.0"`},
		"LICENSE":                          {"Apache License", "Version 2.0, January 2004", fmt.Sprintf("Copyright %d acme\n", time.Now().Year())},
	} {
		got := read(t, filepath.Join(dir, rel))
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s has no %q", rel, w)
			}
		}
	}

	if _, err := NewProvider(ctx, root, ProviderOptions{}, g.run, io.Discard); err == nil || !strings.Contains(err.Error(), "make contracts") {
		t.Errorf("a second time: %v", err)
	}
	other := filepath.Join(t.TempDir(), "tp")
	if _, err := NewProvider(ctx, root, ProviderOptions{Dir: other, Module: "gitlab.example.org/team/tp"}, (&goRecorder{}).run, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(other, "go.mod")), "module gitlab.example.org/team/tp\n") ||
		!strings.Contains(read(t, filepath.Join(other, "main.go")), `"registry.opentofu.org/team/compute"`) {
		t.Error("--dir and --module not used")
	}
}

func TestNewProvider_fails(t *testing.T) {
	ctx := context.Background()
	if _, err := NewProvider(ctx, t.TempDir(), ProviderOptions{}, (&goRecorder{}).run, io.Discard); err == nil {
		t.Error("no project: no error")
	}
	root := newProject(t, Options{Name: "compute"})
	if _, err := NewProvider(ctx, root, ProviderOptions{Dir: filepath.Join(t.TempDir(), "a")}, (&goRecorder{fail: "tool"}).run, io.Discard); err == nil {
		t.Error("the generator failing: no error")
	}
	// a module of one element: the provider's is its name
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module compute\n\ngo 1.27.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "b")
	if _, err := NewProvider(ctx, root, ProviderOptions{Dir: dir}, (&goRecorder{}).run, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "go.mod")), "module terraform-provider-compute\n") {
		t.Error(read(t, filepath.Join(dir, "go.mod")))
	}
}
