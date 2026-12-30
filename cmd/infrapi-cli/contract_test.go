package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testContract is compute's: vms, with typed and bounded fields.
const testContract = `{
  "openapi": "3.0.3",
  "info": {"title": "compute", "version": "v1"},
  "paths": {
    "/apis/compute.infrapi.io/v1/namespaces/{namespace}/vms": {
      "parameters": [{"name": "namespace", "in": "path", "required": true, "schema": {"type": "string"}}],
      "post": {"operationId": "createVM", "summary": "Create a vm.",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/VM"}}}},
        "responses": {"201": {"description": "created"}}}
    },
    "/apis/compute.infrapi.io/v1/namespaces/{namespace}/vms/{name}": {
      "parameters": [{"name": "namespace", "in": "path", "required": true, "schema": {"type": "string"}},
                     {"name": "name", "in": "path", "required": true, "schema": {"type": "string"}}],
      "put": {"operationId": "replaceVM",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/VM"}}}},
        "responses": {"200": {"description": "replaced"}}}
    }
  },
  "components": {"schemas": {
    "ObjectMetadata": {"type": "object", "properties": {"created_at": {"type": "string", "format": "date-time", "readOnly": true}}},
    "VM": {
    "type": "object", "description": "A vm.", "required": ["name", "cpus"],
    "properties": {
      "name": {"type": "string", "description": "Its name."},
      "id": {"type": "string", "readOnly": true},
      "metadata": {"$ref": "#/components/schemas/ObjectMetadata"},
      "cpus": {"type": "integer", "minimum": 1, "maximum": 64, "description": "Its CPUs."},
      "size": {"type": "string", "enum": ["small", "medium", "large"]},
      "tags": {"type": "array", "items": {"type": "string"}},
      "placement": {"type": "object", "properties": {"zone": {"type": "string"}}}
    }}}}
}`

// contractServer serves discovery, compute's contract, and records the
// rest.
func contractServer(t *testing.T) (*[]request, func(args ...string) error) {
	t.Helper()
	var got []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis":
			_, _ = w.Write([]byte(`[{"api":"compute.infrapi.io","version":"v1","resources":[{"name":"vms","namespaced":true}]}]`))
			return
		case "/apis/compute.infrapi.io/v1/-/openapi.json":
			_, _ = w.Write([]byte(testContract))
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = append(got, request{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), string(b), r.ContentLength})
		_, _ = w.Write([]byte(`{"name":"web-1"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("INFRAPI_CONTEXT_FILE", filepath.Join(t.TempDir(), "config"))
	run := func(args ...string) error {
		return newRoot().Run(context.Background(), append([]string{"infrapi-cli"}, args...))
	}
	if err := run("auth", "ctx", "set", "dev", "--server", srv.URL, "--token", "t"); err != nil {
		t.Fatal(err)
	}
	if err := run("auth", "ctx", "ns", "acme"); err != nil {
		t.Fatal(err)
	}
	return &got, run
}

// quiet sends os.Stdout to a file for the test, and returns what was
// written to it.
func quiet(t *testing.T) func() string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = f
	t.Cleanup(func() { os.Stdout = stdout })
	return func() string {
		b, _ := os.ReadFile(f.Name())
		return string(b)
	}
}

// --set builds the body, typed by the contract; a create's <name> is its
// name, an update's when it has none; -d takes YAML; the contract refuses
// a bad value before anything is sent.
func TestVerbsSetAndContract(t *testing.T) {
	got, run := contractServer(t)
	quiet(t)
	ok := []struct {
		args []string
		want string // the body sent
	}{
		{[]string{"create", "vms", "web-1", "--set", "cpus=2", "--set", "size=small", "--set", "tags=a,b", "--set", "placement.zone=eu-west-1a"},
			`{"cpus":2,"name":"web-1","placement":{"zone":"eu-west-1a"},"size":"small","tags":["a","b"]}`},
		{[]string{"create", "vms", "-d", "name: web-2\ncpus: 4\n"}, `{"cpus":4,"name":"web-2"}`},
		{[]string{"create", "vms", "web-3", "-d", `{"cpus": 1}`, "--set", "cpus=8"}, `{"cpus":8,"name":"web-3"}`},
		{[]string{"create", "vms", "-d", `{"name": "web-4", "cpus": 1}`}, `{"name": "web-4", "cpus": 1}`},
		{[]string{"update", "vms", "web-1", "--set", "cpus=16"}, `{"cpus":16,"name":"web-1"}`},
	}
	for _, tc := range ok {
		*got = nil
		if err := run(tc.args...); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(*got) != 1 || (*got)[0].body != tc.want {
			t.Errorf("%v: sent %+v, want the body %s", tc.args, *got, tc.want)
		}
	}

	refused := []struct {
		args []string
		want string
	}{
		{[]string{"create", "vms", "web-1", "--set", "cpus=100"}, "nothing sent"},
		{[]string{"create", "vms", "web-1", "--set", "size=huge"}, "nothing sent"},
		{[]string{"create", "vms", "web-1"}, "nothing sent"}, // cpus required
		{[]string{"create", "vms", "web-1", "--set", "cpus=two"}, "not an integer"},
		{[]string{"create", "vms", "web-1", "--set", "ram=2"}, `no field "ram"`},
		{[]string{"create", "vms", "web-1", "--set", "id=x"}, "read-only"},
		{[]string{"create", "vms", "web-1", "--set", "metadata.created_at=x"}, "read-only"},
		{[]string{"create", "vms", "web-1", "--set", "cpus"}, "key=value"},
		{[]string{"create", "vms", "web-1", "-d", `{"name": "other", "cpus": 1}`}, `body's name is other`},
	}
	for _, tc := range refused {
		*got = nil
		err := run(tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want an error mentioning %q", tc.args, err, tc.want)
		}
		if len(*got) != 0 {
			t.Errorf("%v: sent %+v, want nothing", tc.args, *got)
		}
	}
}

// create <resource> --help lists the fields from the contract.
func TestVerbsHelpFromContract(t *testing.T) {
	_, run := contractServer(t)
	out := quiet(t)
	if err := run("create", "vms", "--help"); err != nil {
		t.Fatal(err)
	}
	help := out()
	for _, want := range []string{"POST", "/apis/compute.infrapi.io/v1/namespaces/{namespace}/vms", "createVM",
		"cpus*", "integer", "1 to 64", "one of small, medium, large", "tags", "[]string", "placement.zone",
		"infrapi-cli create vms -n <namespace> <name> --set cpus=<integer>"} {
		if !strings.Contains(help, want) {
			t.Errorf("create vms --help has no %q:\n%s", want, help)
		}
	}
	for _, ro := range []string{"id ", "metadata"} {
		if strings.Contains(help, ro) {
			t.Errorf("create vms --help lists the read-only %q:\n%s", ro, help)
		}
	}
	// the verb's own help without a resource
	out = quiet(t)
	if err := run("create", "--help"); err != nil {
		t.Fatal(err)
	}
	if h := out(); !strings.Contains(h, "--set") {
		t.Errorf("create --help:\n%s", h)
	}
	// help <verb>, and --help before it: the verb never ran
	for _, args := range [][]string{{"help", "create"}, {"help", "create", "vms"}, {"--help", "create"}} {
		out = quiet(t)
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if h := out(); !strings.Contains(h, "--set") {
			t.Errorf("%v:\n%s", args, h)
		}
	}
	// a usage error shows the verb's own help, not the contract's
	out = quiet(t)
	if err := run("create", "vms", "--nope"); err == nil {
		t.Error("create vms --nope: no error")
	}
	if h := out(); !strings.Contains(h, "--set") || strings.Contains(h, "createVM") {
		t.Errorf("create vms --nope:\n%s", h)
	}
}

// A YAML body is sent as JSON with --raw too.
func TestVerbsRawYAML(t *testing.T) {
	got, run := contractServer(t)
	quiet(t)
	if err := run("create", "--raw", "/apis/compute.infrapi.io/v1/namespaces/acme/vms", "-d", "name: web\ncpus: 2"); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if len(*got) != 1 || json.Unmarshal([]byte((*got)[0].body), &body) != nil || body["name"] != "web" {
		t.Errorf("sent %+v", *got)
	}
}

// A spec without the write's body, generated from the routes say: --help
// says so rather than list no fields.
func TestVerbsHelpNoBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis":
			_, _ = w.Write([]byte(`[{"api":"compute.infrapi.io","version":"v1","resources":[{"name":"hosts","namespaced":false}]}]`))
		case "/apis/compute.infrapi.io/v1/-/openapi.json":
			_, _ = w.Write([]byte(`{"openapi":"3.0.3","info":{"title":"compute","version":"v1"},"paths":{"/apis/compute.infrapi.io/v1/hosts":{"post":{"responses":{"201":{"description":"ok"}}}}}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("INFRAPI_CONTEXT_FILE", filepath.Join(t.TempDir(), "config"))
	run := func(args ...string) error {
		return newRoot().Run(context.Background(), append([]string{"infrapi-cli"}, args...))
	}
	if err := run("auth", "ctx", "set", "dev", "--server", srv.URL, "--token", "t"); err != nil {
		t.Fatal(err)
	}
	stderr := filepath.Join(t.TempDir(), "stderr")
	f, err := os.Create(stderr)
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = saved })
	quiet(t)
	if err := run("create", "hosts", "--help"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(stderr)
	if !strings.Contains(string(b), "-/openapi.json describes no body for POST /apis/compute.infrapi.io/v1/hosts, nor an operationId: a spec generated from its routes") {
		t.Errorf("stderr: %s", b)
	}
}
