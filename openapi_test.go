package ultron_test

// The OpenAPI document of the REST interface (api/openapi.json) against the
// implementation: the operations match the router, the event names match
// the stream, and every response and event the tests receive is checked
// against the document's schema.
//
// The schema check covers the subset of JSON Schema the document uses:
// $ref, oneOf, type (with "null"), enum, properties, required,
// additionalProperties and items. An object schema with properties is
// closed: a property the document does not declare is an error, so the
// document cannot fall behind the implementation.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jacexh/ultron/v3"
)

var openAPI = sync.OnceValues(func() (map[string]any, error) {
	b, err := os.ReadFile("api/openapi.json")
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	return doc, json.Unmarshal(b, &doc)
})

func loadOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	doc, err := openAPI()
	if err != nil {
		t.Fatalf("reading the OpenAPI document: %v", err)
	}
	return doc
}

// operation returns the operation of the document for method and path.
func operation(t *testing.T, method, path string) map[string]any {
	t.Helper()
	paths := loadOpenAPI(t)["paths"].(map[string]any)
	item, ok := paths[path].(map[string]any)
	if !ok {
		t.Fatalf("the OpenAPI document has no path %s", path)
	}
	op, ok := item[strings.ToLower(method)].(map[string]any)
	if !ok {
		t.Fatalf("the OpenAPI document has no operation %s %s", method, path)
	}
	return op
}

func TestOpenAPIDocumentDescribesEveryRouteAndNoOther(t *testing.T) {
	ctl, err := ultron.NewController(nil, ultron.WithMix(restMix()))
	if err != nil {
		t.Fatal(err)
	}
	routes := ctl.Routes()
	var documented []string
	for path, item := range loadOpenAPI(t)["paths"].(map[string]any) {
		for method := range item.(map[string]any) {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	sort.Strings(routes)
	sort.Strings(documented)
	if !slices.Equal(routes, documented) {
		t.Errorf("routes = %v\ndocumented = %v", routes, documented)
	}
}

func TestOpenAPIDocumentNamesEveryStreamedEvent(t *testing.T) {
	events := operation(t, http.MethodGet, "/api/v1/events")["x-events"].(map[string]any)
	var documented []string
	for name := range events {
		documented = append(documented, name)
	}
	pushed := ultron.PushNames()
	sort.Strings(documented)
	sort.Strings(pushed)
	if !slices.Equal(pushed, documented) {
		t.Errorf("pushed events = %v, documented = %v", pushed, documented)
	}
}

func TestControllerServesItsOpenAPIDocument(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	status, body := call(t, srv, http.MethodGet, "/api/v1/openapi.json", nil)
	want, err := os.ReadFile("api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || !bytes.Equal(body, want) {
		t.Errorf("GET /api/v1/openapi.json: status %d, %d bytes; want 200 and api/openapi.json", status, len(body))
	}
}

// checkResponse fails the test unless the document declares the status of
// the response for the operation, and its body matches the schema.
func checkResponse(t *testing.T, method, path string, resp *http.Response, body []byte) {
	t.Helper()
	path, _, _ = strings.Cut(path, "?")
	responses := operation(t, method, path)["responses"].(map[string]any)
	r, ok := responses[strconv.Itoa(resp.StatusCode)].(map[string]any)
	if !ok {
		t.Errorf("%s %s: status %d is not documented: %s", method, path, resp.StatusCode, body)
		return
	}
	content := r["content"].(map[string]any)
	ctype, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	media, ok := content[ctype].(map[string]any)
	if !ok {
		t.Errorf("%s %s: status %d: content type %q is not documented", method, path, resp.StatusCode, ctype)
		return
	}
	if ctype != "application/json" {
		return
	}
	checkJSON(t, fmt.Sprintf("%s %s %d", method, path, resp.StatusCode), media["schema"].(map[string]any), body)
}

// checkEvent fails the test unless data matches the documented schema of
// the stream event name.
func checkEvent(t *testing.T, name string, data []byte) {
	t.Helper()
	events := operation(t, http.MethodGet, "/api/v1/events")["x-events"].(map[string]any)
	schema, ok := events[name].(map[string]any)
	if !ok {
		t.Errorf("event %q is not documented", name)
		return
	}
	checkJSON(t, "event "+name, schema, data)
}

func checkJSON(t *testing.T, what string, schema map[string]any, data []byte) {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	for _, problem := range (&schemaChecker{doc: loadOpenAPI(t)}).check(schema, v, "$") {
		t.Errorf("%s: %s", what, problem)
	}
}

type schemaChecker struct{ doc map[string]any }

func (c *schemaChecker) resolve(ref string) map[string]any {
	node := any(c.doc)
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		node = node.(map[string]any)[part]
	}
	return node.(map[string]any)
}

func (c *schemaChecker) check(s map[string]any, v any, at string) []string {
	if ref, ok := s["$ref"].(string); ok {
		return c.check(c.resolve(ref), v, at)
	}
	if alts, ok := s["oneOf"].([]any); ok {
		matched := 0
		var first []string
		for _, alt := range alts {
			p := c.check(alt.(map[string]any), v, at)
			if len(p) == 0 {
				matched++
			} else if first == nil {
				first = p
			}
		}
		if matched != 1 {
			return append([]string{fmt.Sprintf("%s: matches %d of the oneOf schemas", at, matched)}, first...)
		}
		return nil
	}
	if t, ok := s["type"]; ok && !typeMatches(t, v) {
		return []string{fmt.Sprintf("%s: %v is not of type %v", at, short(v), t)}
	}
	if enum, ok := s["enum"].([]any); ok && !slices.ContainsFunc(enum, func(e any) bool { return e == v }) {
		return []string{fmt.Sprintf("%s: %v is not one of %v", at, short(v), enum)}
	}
	var problems []string
	switch v := v.(type) {
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		required := map[string]bool{}
		for _, r := range asList(s["required"]) {
			required[r.(string)] = true
		}
		for name := range required {
			if _, ok := v[name]; !ok {
				problems = append(problems, fmt.Sprintf("%s: required property %s is missing", at, name))
			}
		}
		for name, pv := range v {
			if ps, ok := props[name].(map[string]any); ok {
				problems = append(problems, c.check(ps, pv, at+"."+name)...)
			} else if extra, ok := s["additionalProperties"].(map[string]any); ok {
				problems = append(problems, c.check(extra, pv, at+"."+name)...)
			} else if s["additionalProperties"] != true && props != nil {
				problems = append(problems, fmt.Sprintf("%s: property %s is not documented", at, name))
			}
		}
	case []any:
		if items, ok := s["items"].(map[string]any); ok {
			for i, e := range v {
				problems = append(problems, c.check(items, e, fmt.Sprintf("%s[%d]", at, i))...)
			}
		}
	}
	return problems
}

func typeMatches(t, v any) bool {
	if ts, ok := t.([]any); ok {
		return slices.ContainsFunc(ts, func(t any) bool { return typeMatches(t, v) })
	}
	switch t {
	case "null":
		return v == nil
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	}
	return false
}

func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 80 {
		return string(b[:80]) + "…"
	}
	return string(b)
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}
