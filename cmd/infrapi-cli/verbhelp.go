package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/urfave/cli/v3"

	"github.com/infrapi/cli/internal/ui"
)

// verbHelp is a verb's --help: with a <resource>, the operation it calls
// and what it takes, from the resource's API's contract; the verb's own
// help without, or when the contract can't be read.
func verbHelp(ctx context.Context, cmd *cli.Command, verb, method string, spec verbSpec) error {
	if cmd.Args().Len() == 0 {
		return cli.DefaultShowCommandHelp(ctx, cmd.Root(), verb)
	}
	typed := cmd.Args().Get(0)
	generic := func(why error) error {
		if err := cli.DefaultShowCommandHelp(ctx, cmd.Root(), verb); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(ui.Stderr(), "\n%s no fields for %s: %s\n", ui.Warn("note:"), typed, why)
		return nil
	}
	c, err := resolveContext(cmd)
	if err != nil {
		return generic(err)
	}
	ref, err := resolveResource(ctx, c, typed)
	if err != nil {
		return generic(err)
	}
	k, err := fetchContract(ctx, c, ref)
	if err != nil {
		return generic(err)
	}
	// any namespace and name match the contract's parameters
	path := fmt.Sprintf("/apis/%s/%s/", ref.Api, ref.Version)
	if ref.Namespaced {
		path += "namespaces/namespace/"
	}
	path += ref.Base()
	if spec.name == nameOptional && cmd.Args().Len() > 1 || spec.name == nameRequired || ref.Action() != "" {
		path += "/name"
	}
	if a := ref.Action(); a != "" {
		path += "/" + a
	}
	route, _ := k.operation(method, path)
	w := ui.Stdout()
	if route == nil {
		return fmt.Errorf("%s: %s's contract has no %s %s: the API does not %s %s", verb, ref.Api, method, path, verb, typed)
	}
	op := route.Operation
	_, _ = fmt.Fprintf(w, "%s %s %s\n", ui.Bold(method), ui.Name(route.Path), ui.Faint(op.OperationID))
	if text := strings.TrimSpace(firstNonEmpty(op.Summary, op.Description)); text != "" {
		_, _ = fmt.Fprintf(w, "%s\n", text)
	}

	if q := queryParams(op); len(q) > 0 {
		_, _ = fmt.Fprintf(w, "\n%s (--field-selector key=value,...)\n", ui.Bold("QUERY PARAMETERS"))
		if err := ui.Table(w, []string{"NAME", "TYPE", "DESCRIPTION"}, q, nil); err != nil {
			return err
		}
	}

	body := bodySchema(route)
	if body == nil {
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			// a write with no body: a spec generated from the routes, not
			// the API's contract, an older release's say
			why := ""
			if op.OperationID == "" {
				why = ", nor an operationId: a spec generated from its routes, not its contract? An older release of " + ref.Api + " may serve one"
			}
			_, _ = fmt.Fprintf(ui.Stderr(), "%s %s describes no body for %s %s%s\n", ui.Warn("note:"), k.url, method, route.Path, why)
		}
		return usageLine(w, verb, typed, ref, nil)
	}
	if body.Description != "" {
		_, _ = fmt.Fprintf(w, "\n%s\n", strings.TrimSpace(body.Description))
	}
	fs := fields(body)
	rows := make([][]string, 0, len(fs))
	for _, f := range fs {
		name := f.path
		if f.required {
			name += "*"
		}
		desc := strings.Join(strings.Fields(f.schema.Description), " ")
		if c := constraints(f.schema); c != "" {
			desc = strings.TrimSpace(desc + " (" + c + ")")
		}
		rows = append(rows, []string{name, typeName(f.schema), desc})
	}
	_, _ = fmt.Fprintf(w, "\n%s (--set key=value; * required; read-only ones left out)\n", ui.Bold("FIELDS"))
	if err := ui.Table(w, []string{"FIELD", "TYPE", "DESCRIPTION"}, rows, nil); err != nil {
		return err
	}
	for _, f := range fs {
		if strings.Contains(f.path, "[]") || !f.schema.Type.Is(openapi3.TypeArray) || f.schema.Items == nil ||
			f.schema.Items.Value == nil || !f.schema.Items.Value.Type.Is(openapi3.TypeObject) {
			continue
		}
		_, _ = fmt.Fprintf(w, "\n%s is a list of objects: give it in --data or --filename, JSON or YAML, --set on top:\n  %s\n",
			ui.Name(f.path), ui.Cmd(fmt.Sprintf("-d '%s: [{%s}]'", f.path, exampleItem(f.schema.Items.Value))))
	}
	return usageLine(w, verb, typed, ref, fs)
}

// exampleItem is an object of s's fields, placeholders for values, as a
// YAML flow mapping.
func exampleItem(s *openapi3.Schema) string {
	var parts []string
	for _, f := range fields(s) {
		if strings.Contains(f.path, ".") || strings.Contains(f.path, "[]") {
			continue
		}
		v := "…"
		if f.schema.Type.Is(openapi3.TypeArray) {
			v = "[…]"
		}
		parts = append(parts, f.path+": "+v)
	}
	return strings.Join(parts, ", ")
}

// usageLine is an example of the call, its required fields set.
func usageLine(w io.Writer, verb, typed string, ref resourceRef, fs []field) error {
	line := "infrapi-cli " + verb + " " + typed
	if ref.Namespaced {
		line += " -n <namespace>"
	}
	line += " <name>"
	for _, f := range fs {
		if !f.required || f.path == "name" || strings.Contains(f.path, "[]") {
			continue
		}
		if f.schema.Type.Is(openapi3.TypeObject) && len(f.schema.Properties) > 0 {
			continue
		}
		line += " --set " + f.path + "=<" + typeName(f.schema) + ">"
	}
	_, _ = fmt.Fprintf(w, "\n%s\n  %s\n", ui.Bold("USAGE"), ui.Cmd(line))
	return nil
}

// queryParams are an operation's query parameters, as --help lists them.
func queryParams(op *openapi3.Operation) [][]string {
	var rows [][]string
	for _, p := range op.Parameters {
		if p == nil || p.Value == nil || p.Value.In != openapi3.ParameterInQuery {
			continue
		}
		t := "string"
		if p.Value.Schema != nil && p.Value.Schema.Value != nil {
			t = typeName(p.Value.Schema.Value)
		}
		rows = append(rows, []string{url.QueryEscape(p.Value.Name), t, strings.Join(strings.Fields(p.Value.Description), " ")})
	}
	return rows
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
