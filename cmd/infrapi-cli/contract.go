// The API's contract, as the verbs read it: every API on infrapi/kut, and
// Kayra's own groups, serve theirs at <root>/-/openapi.json. From it, a
// verb shows the fields an operation takes (create <resource> --help),
// types the values of --set, and checks a request before sending it, with
// the validator infrapi/kut runs on the server (kin-openapi): a request
// the contract refuses is never sent.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/infrapi/cli/internal/clicontext"
)

// contract is one API group's contract, ready to match a request.
type contract struct {
	url    string
	router routers.Router
}

// fetchContract reads the contract of ref's API group, from c's server.
func fetchContract(ctx context.Context, c clicontext.Context, ref resourceRef) (*contract, error) {
	specURL := fmt.Sprintf("%s/apis/%s/%s/-/openapi.json", strings.TrimRight(c.Server, "/"), ref.Api, ref.Version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, specURL, nil)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := http.DefaultClient.Do(req) //#nosec G704 -- the context's own server, a path built from discovery
	if err != nil {
		return nil, fmt.Errorf("read the contract of %s: %w", ref.Api, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read the contract of %s: %w", ref.Api, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the contract of %s, %s: %s", ref.Api, specURL, resp.Status)
	}
	doc, err := openapi3.NewLoader().LoadFromData(data)
	if err != nil {
		return nil, fmt.Errorf("the contract of %s: %w", ref.Api, err)
	}
	// match the paths whatever host the server is reached on
	doc.Servers = openapi3.Servers{{URL: "/"}}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, fmt.Errorf("the contract of %s: %w", ref.Api, err)
	}
	return &contract{url: specURL, router: router}, nil
}

// operation is the contract's operation for method on path, nil when it
// has none.
func (k *contract) operation(method, path string) (*routers.Route, map[string]string) {
	req, err := http.NewRequest(method, path, nil) //#nosec G704 -- matched, never sent
	if err != nil {
		return nil, nil
	}
	route, params, err := k.router.FindRoute(req)
	if err != nil {
		return nil, nil
	}
	return route, params
}

// bodySchema is the JSON body an operation takes, nil when it takes none.
func bodySchema(route *routers.Route) *openapi3.Schema {
	if route == nil || route.Operation.RequestBody == nil || route.Operation.RequestBody.Value == nil {
		return nil
	}
	mt := route.Operation.RequestBody.Value.Content.Get("application/json")
	if mt == nil || mt.Schema == nil {
		return nil
	}
	return mt.Schema.Value
}

// check validates a request, its path, query and body, against the
// contract, as infrapi/kut does on the server; nil when the contract has
// no such operation, the server's to answer.
func (k *contract) check(ctx context.Context, method, path string, body []byte) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, r) //#nosec G704 -- checked, never sent
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	route, params, err := k.router.FindRoute(req)
	if err != nil {
		return nil
	}
	err = openapi3filter.ValidateRequest(ctx, &openapi3filter.RequestValidationInput{
		Request: req, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	})
	if err != nil {
		return errors.New(contractReason(err))
	}
	return nil
}

// contractReason is infrapi/kut's: what a caller can act on, without the
// schema kin-openapi appends.
func contractReason(err error) string {
	var re *openapi3filter.RequestError
	msg := err.Error()
	if errors.As(err, &re) {
		msg = re.Error()
	}
	if i := strings.Index(msg, "\nSchema:"); i > 0 {
		msg = msg[:i]
	}
	return strings.TrimSpace(msg)
}

// field is one value a body takes, as --help lists it and --set names it.
type field struct {
	path     string // metadata.namespace; rules[].apis under an array of objects
	schema   *openapi3.Schema
	required bool
}

// fields flattens s's writable properties, read-only ones left out:
// an object's into dotted paths, an array of objects' into path[].
func fields(s *openapi3.Schema) []field {
	var out []field
	var walk func(prefix string, s *openapi3.Schema)
	walk = func(prefix string, s *openapi3.Schema) {
		names := make([]string, 0, len(s.Properties))
		for n := range s.Properties {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool {
			// required first, then the contract's names in order
			ri, rj := contains(s.Required, names[i]), contains(s.Required, names[j])
			if ri != rj {
				return ri
			}
			return names[i] < names[j]
		})
		for _, n := range names {
			ref := s.Properties[n]
			if ref == nil || !writable(ref.Value) {
				continue
			}
			p := ref.Value
			path := prefix + n
			out = append(out, field{path: path, schema: p, required: contains(s.Required, n)})
			switch {
			case p.Type.Is(openapi3.TypeObject) && len(p.Properties) > 0:
				walk(path+".", p)
			case p.Type.Is(openapi3.TypeArray) && p.Items != nil && p.Items.Value != nil && len(p.Items.Value.Properties) > 0:
				walk(path+"[].", p.Items.Value)
			}
		}
	}
	if s != nil {
		walk("", s)
	}
	return out
}

// writable tells a property a request may send: not read-only, and an
// object with properties has one writable at least. A $ref's readOnly
// sibling is lost in OpenAPI 3.0 ({$ref: ObjectMetadata, readOnly:
// true}): its properties, all read-only, tell it.
func writable(s *openapi3.Schema) bool {
	if s == nil || s.ReadOnly {
		return false
	}
	if !s.Type.Is(openapi3.TypeObject) || len(s.Properties) == 0 {
		return true
	}
	for _, p := range s.Properties {
		if p != nil && writable(p.Value) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// typeName is a schema's type as --help shows it: string, integer,
// []string, map[string]string, object.
func typeName(s *openapi3.Schema) string {
	switch {
	case s.Type.Is(openapi3.TypeArray):
		if s.Items != nil && s.Items.Value != nil {
			return "[]" + typeName(s.Items.Value)
		}
		return "[]any"
	case s.Type.Is(openapi3.TypeObject):
		if len(s.Properties) == 0 && s.AdditionalProperties.Schema != nil && s.AdditionalProperties.Schema.Value != nil {
			return "map[string]" + typeName(s.AdditionalProperties.Schema.Value)
		}
		return "object"
	case s.Type != nil && len(*s.Type) > 0:
		return (*s.Type)[0]
	}
	return "any"
}

// constraints are what --help says a value must be, beside its type:
// one of an enum, its bounds, its length.
func constraints(s *openapi3.Schema) string {
	var c []string
	if len(s.Enum) > 0 {
		vals := make([]string, 0, len(s.Enum))
		for _, e := range s.Enum {
			vals = append(vals, fmt.Sprint(e))
		}
		c = append(c, "one of "+strings.Join(vals, ", "))
	}
	switch {
	case s.Min != nil && s.Max != nil:
		c = append(c, fmt.Sprintf("%v to %v", *s.Min, *s.Max))
	case s.Min != nil:
		c = append(c, fmt.Sprintf("at least %v", *s.Min))
	case s.Max != nil:
		c = append(c, fmt.Sprintf("at most %v", *s.Max))
	}
	if s.MaxLength != nil {
		c = append(c, fmt.Sprintf("%d characters at most", *s.MaxLength))
	}
	if s.Default != nil {
		c = append(c, fmt.Sprintf("default %v", s.Default))
	}
	return strings.Join(c, "; ")
}

// applySet sets one --set key=value in body, its value typed by the
// field's schema in s: an integer, a number or a boolean as such, a list
// split on commas, a map's entry under key.entry.
func applySet(body map[string]any, s *openapi3.Schema, set string) error {
	key, raw, ok := strings.Cut(set, "=")
	if !ok || key == "" {
		return fmt.Errorf("--set %q: key=value, metadata.namespace=acme say", set)
	}
	parts := strings.Split(key, ".")
	cur, schema := body, s
	for i, p := range parts {
		var next *openapi3.Schema
		switch {
		case schema == nil:
		case schema.Properties[p] != nil:
			next = schema.Properties[p].Value
		case len(schema.Properties) == 0 && schema.AdditionalProperties.Schema != nil:
			next = schema.AdditionalProperties.Schema.Value
		}
		if next == nil {
			return fmt.Errorf("--set %s: the body has no field %q%s", key, strings.Join(parts[:i+1], "."), known(schema))
		}
		if !writable(next) {
			return fmt.Errorf("--set %s: %s is read-only, the API's to set", key, strings.Join(parts[:i+1], "."))
		}
		if i == len(parts)-1 {
			v, err := typed(next, raw)
			if err != nil {
				return fmt.Errorf("--set %s: %w", key, err)
			}
			cur[p] = v
			return nil
		}
		if !next.Type.Is(openapi3.TypeObject) {
			return fmt.Errorf("--set %s: %s is a %s, not an object", key, strings.Join(parts[:i+1], "."), typeName(next))
		}
		child, ok := cur[p].(map[string]any)
		if !ok {
			child = map[string]any{}
			cur[p] = child
		}
		cur, schema = child, next
	}
	return nil
}

// known lists the fields of s, for an error naming one it lacks.
func known(s *openapi3.Schema) string {
	if s == nil || len(s.Properties) == 0 {
		return ""
	}
	var names []string
	for n, p := range s.Properties {
		if p != nil && writable(p.Value) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return " (it has " + strings.Join(names, ", ") + ")"
}

// typed is raw as s's type takes it.
func typed(s *openapi3.Schema, raw string) (any, error) {
	switch {
	case s.Type.Is(openapi3.TypeInteger):
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", raw)
		}
		return n, nil
	case s.Type.Is(openapi3.TypeNumber):
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", raw)
		}
		return n, nil
	case s.Type.Is(openapi3.TypeBoolean):
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", raw)
		}
		return b, nil
	case s.Type.Is(openapi3.TypeArray):
		out := []any{}
		if raw == "" {
			return out, nil
		}
		item := &openapi3.Schema{}
		if s.Items != nil && s.Items.Value != nil {
			item = s.Items.Value
		}
		if item.Type.Is(openapi3.TypeObject) || item.Type.Is(openapi3.TypeArray) {
			return nil, fmt.Errorf("a list of %s: set it with --data or --filename", typeName(item))
		}
		for _, v := range strings.Split(raw, ",") {
			t, err := typed(item, v)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, nil
	case s.Type.Is(openapi3.TypeObject):
		return nil, errors.New("an object: set its fields, key.field=value")
	}
	return raw, nil
}

// pathOnly is path without its query, as a route is matched.
func pathOnly(path string) string {
	u, err := url.Parse(path)
	if err != nil {
		return path
	}
	return u.Path
}
