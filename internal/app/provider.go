package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/infrapi/cli/internal/dev"
)

// ProviderOptions are a provider repository's: infrapi-cli app provider's
// flags.
type ProviderOptions struct {
	// Dir is the repository's directory: terraform-provider-<name> beside
	// the API's project when empty.
	Dir string
	// Module is its Go module: the API's, its last element
	// terraform-provider-<name>, when empty.
	Module string
}

// NewProvider writes the OpenTofu/Terraform provider of the API in root as
// a repository of its own, terraform-provider-<name>, the name the public
// registries read a provider from: its contracts copied in api/, its
// provider package, docs/ for the registries, an Apache 2.0 LICENSE (the year's,
// its module's owner), its signed release
// (.goreleaser.yaml, the CI's gpg-sign) and the generator as a tool in its
// go.mod; then it generates its definitions and docs. dir is the
// repository's.
func NewProvider(ctx context.Context, root string, o ProviderOptions, run GoFunc, out io.Writer) (dir string, err error) {
	info, err := Describe(root)
	if err != nil {
		return "", err
	}
	module, err := modulePath(root)
	if err != nil {
		return "", err
	}
	repo := "terraform-provider-" + info.Name
	dir = o.Dir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(root), repo)
	}
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("app provider: %s exists: make contracts there copies the contracts again", dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if o.Module == "" {
		o.Module = path.Join(path.Dir(module), repo)
		if path.Dir(module) == "." {
			o.Module = repo
		}
	}
	apiDir, err := filepath.Rel(dir, root)
	if err != nil {
		apiDir = root
	}
	contracts, err := readContracts(filepath.Join(root, "api"))
	if err != nil {
		return "", err
	}
	var files []string
	for _, c := range contracts {
		files = append(files, "api/"+c.File)
	}
	vars := map[string]any{
		"Name": info.Name, "Title": exported(info.Name), "Group": info.Group, "Module": o.Module,
		"EnvPrefix": dev.EnvPrefix(info.Name), "Namespace": registryNamespace(o.Module), "APIDir": filepath.ToSlash(apiDir),
		"Contracts": files, "GoVersion": GoVersion, "CIRef": CIRef, "Year": time.Now().Year(),
	}
	if _, err := render("templates/provider", dir, vars, false); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "api"), 0o755); err != nil { //#nosec G301 -- a source directory
		return "", err
	}
	for _, c := range contracts {
		data, err := os.ReadFile(filepath.Join(root, "api", c.File)) //#nosec G304 -- the project's own contract
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, "api", c.File), data, 0o644); err != nil { //#nosec G306 G703 -- a copy of the contract
			return "", err
		}
	}
	for _, args := range [][]string{
		{"get", "-tool", GeneratorModule + "@" + GeneratorVersion},
		append([]string{"tool", "terraform-provider-generator", "-package", "provider", "-o", "internal/provider/zz_generated.go"}, files...),
		{"mod", "tidy"},
		{"run", "./internal/cmd/docs"},
	} {
		if err := run(ctx, dir, out, args...); err != nil {
			return dir, err
		}
	}
	return dir, nil
}
