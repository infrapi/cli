package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/infrapi/cli/internal/dev"
)

// The project's OpenTofu/Terraform provider.
const (
	// GeneratorModule writes the provider's definitions and runs them
	// (its runtime package): the project's go.mod pins it, as a tool.
	GeneratorModule = "github.com/infrapi/terraform-provider-generator"
	// GeneratorVersion is the version app generate --terraform pins.
	GeneratorVersion = "v0.1.0"
	// TerraformDir is the provider's package, zz_generated.go its
	// definitions.
	TerraformDir = "internal/terraform"
)

// GoFunc runs go with args in dir, printed first with a + prefix.
type GoFunc func(ctx context.Context, dir string, out io.Writer, args ...string) error

// RunGo is GoFunc with the go on the PATH, its output to out.
func RunGo(ctx context.Context, dir string, out io.Writer, args ...string) error {
	_, _ = fmt.Fprintln(out, "+ go "+strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, "go", args...) //#nosec G204 -- go, on the project's own module
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// HasTerraform tells whether the project in root has its provider:
// app generate writes its definitions again.
func HasTerraform(root string) bool {
	return fileExists(filepath.Join(root, TerraformDir, "provider.go"))
}

// AddTerraform gives the project in root its OpenTofu/Terraform provider,
// once: cmd/terraform-provider-<name>, internal/terraform/provider.go,
// terraform-registry-manifest.json and .goreleaser.terraform.yaml (its
// signed release), the files it has kept as they are; terraform-provider:
// true in its CI (releaseProvider); the generator as a tool in its go.mod.
// Then it writes the definitions (GenerateTerraform) and tidies go.mod.
// written are the files written or changed.
func AddTerraform(ctx context.Context, root string, run GoFunc, out io.Writer) (written []string, err error) {
	info, err := Describe(root)
	if err != nil {
		return nil, err
	}
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	vars := map[string]any{
		"Name": info.Name, "Title": exported(info.Name), "Group": info.Group, "Module": module,
		"EnvPrefix": dev.EnvPrefix(info.Name), "Namespace": registryNamespace(module),
		"GitLab": fileExists(filepath.Join(root, ".gitlab-ci.yml")),
	}
	if written, err = render("templates/terraform", root, vars, true); err != nil {
		return nil, err
	}
	ci, err := releaseProvider(root)
	if err != nil {
		return nil, err
	}
	written = append(written, ci...)
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod")) //#nosec G304 -- the project's own go.mod
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(gomod, []byte("tool "+GeneratorModule)) {
		if err := run(ctx, root, out, "get", "-tool", GeneratorModule+"@"+GeneratorVersion); err != nil {
			return nil, err
		}
	}
	if err := GenerateTerraform(ctx, root, run, out); err != nil {
		return nil, err
	}
	return written, run(ctx, root, out, "mod", "tidy")
}

// GenerateTerraform writes internal/terraform/zz_generated.go from the
// contracts, api/*.yaml, with the generator go.mod pins: the provider's
// resources, data sources and the API's roots.
func GenerateTerraform(ctx context.Context, root string, run GoFunc, out io.Writer) error {
	contracts, err := readContracts(filepath.Join(root, "api"))
	if err != nil {
		return err
	}
	args := []string{"tool", "terraform-provider-generator", "-package", "terraform", "-o", filepath.ToSlash(filepath.Join(TerraformDir, "zz_generated.go"))}
	for _, c := range contracts {
		args = append(args, "api/"+c.File)
	}
	return run(ctx, root, out, args...)
}

// registryNamespace is the provider's namespace in a registry, from the
// module: github.com/acme/compute's acme; example otherwise.
func registryNamespace(module string) string {
	parts := strings.Split(module, "/")
	if len(parts) >= 3 && strings.Contains(parts[0], ".") && parts[0] != "example.com" {
		return parts[1]
	}
	return "example"
}

// ciFiles are the CI files app init writes, the input releaseProvider sets
// beside their binary.
var ciFiles = []string{filepath.Join(".github", "workflows", "ci.yml"), ".gitlab-ci.yml"}

// releaseProvider sets infrapi/ci's terraform-provider input in the
// project's CI, under its binary's: the release runs
// .goreleaser.terraform.yaml too, signed. A CI that has it, or none, is
// left as it is; one without the binary's input is an error saying what to
// add. changed are the files changed.
func releaseProvider(root string) (changed []string, err error) {
	for _, rel := range ciFiles {
		path := filepath.Join(root, rel)
		data, err := os.ReadFile(path) //#nosec G304 -- the project's own CI
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if bytes.Contains(data, []byte("terraform-provider:")) {
			continue
		}
		m := binaryInput.FindSubmatchIndex(data)
		if m == nil {
			return nil, fmt.Errorf("%s: no binary input: add terraform-provider: true to infrapi/ci's inputs, for the provider's release", rel)
		}
		indent := string(data[m[2]:m[3]])
		line := indent + "terraform-provider: true   # the provider's signed release, .goreleaser.terraform.yaml: GPG_PRIVATE_KEY, PASSPHRASE\n"
		out := append(append(append([]byte{}, data[:m[1]]...), line...), data[m[1]:]...)
		if err := os.WriteFile(path, out, 0o644); err != nil { //#nosec G306 G703 -- the project's CI, as app init wrote it
			return nil, err
		}
		changed = append(changed, rel)
	}
	return changed, nil
}

// binaryInput is infrapi/ci's binary input, a whole line, its indentation
// the first group.
var binaryInput = regexp.MustCompile(`(?m)^( +)binary: .*\n`)
