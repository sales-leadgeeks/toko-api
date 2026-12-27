// Package openapitest checks HTTP traffic against openapi.yaml. It is imported
// only from _test.go files.
//
// The document is OpenAPI 3.1, whose schemas are plain JSON Schema 2020-12, so
// they are compiled as written. Two rules go beyond standard validation:
//
//   - Properties the document does not mention are errors. A deliberately
//     free-form object needs `additionalProperties: true`, and a value of any
//     kind a schema without a type.
//   - An error status documented without a schema must still return the shared
//     ApiError envelope.
package openapitest

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v3"
)

const (
	docURL        = "openapi.yaml"
	errorEnvelope = "/components/schemas/ApiError"
	jsonType      = "application/json"
)

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Spec is a loaded OpenAPI document.
type Spec struct {
	doc map[string]any
	ops map[string]operation
	// plain holds the schemas as written; closed rejects undocumented
	// properties on top.
	plain, closed *schemas
}

type schemas struct {
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

type operation struct {
	// ptr is the JSON pointer of the operation object.
	ptr string
	obj map[string]any
}

// Load reads and indexes the OpenAPI document at path.
func Load(path string) (*Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse indexes an OpenAPI document.
func Parse(raw []byte) (*Spec, error) {
	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse OpenAPI document: %w", err)
	}
	doc, ok := toJSON(parsed).(map[string]any)
	if !ok {
		return nil, errors.New("OpenAPI document is not an object")
	}
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1") {
		return nil, fmt.Errorf("OpenAPI version %q: only 3.1 schemas are JSON Schema", v)
	}
	s := &Spec{doc: doc, ops: map[string]operation{}}
	paths, _ := doc["paths"].(map[string]any)
	for path, item := range paths {
		pathItem, _ := item.(map[string]any)
		for _, m := range methods {
			if op, ok := pathItem[m].(map[string]any); ok {
				s.ops[strings.ToUpper(m)+" "+path] = operation{ptr: "/paths/" + escape(path) + "/" + m, obj: op}
			}
		}
	}
	var err error
	if s.plain, err = newSchemas(doc); err != nil {
		return nil, err
	}
	if s.closed, err = newSchemas(closeObjects(doc)); err != nil {
		return nil, err
	}
	return s, nil
}

func newSchemas(doc map[string]any) (*schemas, error) {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	if err := c.AddResource(docURL, doc); err != nil {
		return nil, err
	}
	return &schemas{compiler: c, compiled: map[string]*jsonschema.Schema{}}, nil
}

// Operations lists every documented operation as "METHOD /path", sorted.
func (s *Spec) Operations() []string {
	out := make([]string, 0, len(s.ops))
	for k := range s.ops {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Has reports whether op ("METHOD /path") is documented.
func (s *Spec) Has(op string) bool { _, ok := s.ops[op]; return ok }

// RequiresAuth reports whether op declares a security requirement.
func (s *Spec) RequiresAuth(op string) bool { return len(s.security(s.ops[op])) > 0 }

// security lists the schemes op requires.
func (s *Spec) security(op operation) []string {
	sec, ok := op.obj["security"]
	if !ok {
		sec = s.doc["security"]
	}
	var schemes []string
	list, _ := sec.([]any)
	for _, e := range list {
		alternative, _ := e.(map[string]any)
		for scheme := range alternative {
			schemes = append(schemes, scheme)
		}
	}
	return schemes
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

// Lint reports structural problems of the document: operations without a 2xx
// or 3xx response, undeclared path parameters and security schemes, `nullable`
// (removed in OpenAPI 3.1, use `type: [string, 'null']`) and schemas that do
// not compile.
func (s *Spec) Lint() []string {
	var problems []string
	walk(s.doc, "", func(ptr string, node map[string]any) {
		if _, ok := node["nullable"].(bool); ok {
			problems = append(problems, ptr+": `nullable` has no effect in OpenAPI 3.1, use a type list with 'null'")
		}
		if ref, ok := node["$ref"].(string); ok {
			if _, err := s.resolve(ref); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", ptr, err))
			}
		}
	})
	for _, name := range s.Operations() {
		op := s.ops[name]
		_, path, _ := strings.Cut(name, " ")
		declared := map[string]bool{}
		item, _ := s.doc["paths"].(map[string]any)[path].(map[string]any)
		for _, holder := range []map[string]any{item, op.obj} {
			params, _ := holder["parameters"].([]any)
			for _, p := range params {
				if param, _, err := s.deref(p, ""); err == nil && param["in"] == "path" {
					n, _ := param["name"].(string)
					declared[n] = true
				}
			}
		}
		for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
			if !declared[m[1]] {
				problems = append(problems, fmt.Sprintf("%s: path parameter %q is not declared", name, m[1]))
			}
		}
		for _, scheme := range s.security(op) {
			if _, err := s.resolve("#/components/securitySchemes/" + scheme); err != nil {
				problems = append(problems, fmt.Sprintf("%s: security scheme %q is not declared", name, scheme))
			}
		}
		if media, ptr := s.media(op.obj["requestBody"], op.ptr+"/requestBody"); media != nil {
			problems = append(problems, s.lintMedia(name+" request body", media, ptr)...)
		}
		responses, _ := op.obj["responses"].(map[string]any)
		success := false
		for status, r := range responses {
			success = success || strings.HasPrefix(status, "2") || strings.HasPrefix(status, "3")
			media, ptr := s.media(r, op.ptr+"/responses/"+escape(status))
			problems = append(problems, s.lintMedia(name+" "+status, media, ptr)...)
		}
		if !success {
			problems = append(problems, name+": no 2xx or 3xx response is documented")
		}
	}
	sort.Strings(problems)
	return problems
}

func (s *Spec) lintMedia(where string, media map[string]any, ptr string) []string {
	var problems []string
	for ct, m := range media {
		mt, _ := m.(map[string]any)
		if mt["schema"] == nil {
			problems = append(problems, fmt.Sprintf("%s: %s has no schema", where, ct))
			continue
		}
		if _, err := s.plain.at(ptr + "/" + escape(ct) + "/schema"); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", where, err))
		}
	}
	return problems
}

// CheckRequest compares the body of an accepted request with the documented one.
func (s *Spec) CheckRequest(op, contentType string, body []byte) error {
	o, ok := s.ops[op]
	if !ok {
		return fmt.Errorf("%s is not documented", op)
	}
	media, ptr := s.media(o.obj["requestBody"], o.ptr+"/requestBody")
	if len(body) == 0 {
		rb, _, err := s.deref(o.obj["requestBody"], "")
		if err == nil && rb["required"] == true {
			return errors.New("request body is documented as required, but a request without one was accepted")
		}
		return nil
	}
	if media == nil {
		return errors.New("the request body is not documented")
	}
	return s.checkBody("request body", media, ptr, contentType, body)
}

// CheckResponse compares a response with the documented one: the status, the
// content type and, for JSON, the body.
func (s *Spec) CheckResponse(op string, status int, header http.Header, body []byte) error {
	o, ok := s.ops[op]
	if !ok {
		return fmt.Errorf("%s is not documented", op)
	}
	responses, _ := o.obj["responses"].(map[string]any)
	key := ""
	for _, k := range []string{strconv.Itoa(status), strconv.Itoa(status/100) + "XX", "default"} {
		if _, ok := responses[k]; ok {
			key = k
			break
		}
	}
	if key == "" {
		return fmt.Errorf("status %d is not documented", status)
	}
	media, ptr := s.media(responses[key], o.ptr+"/responses/"+escape(key))
	contentType := header.Get("Content-Type")
	if media == nil {
		switch {
		case len(body) == 0:
			return nil
		case status >= http.StatusBadRequest:
			return s.checkSchema("error body", errorEnvelope, contentType, body)
		default:
			return fmt.Errorf("status %d is documented without a body, but the handler returned %s", status, describe(contentType, body))
		}
	}
	if len(body) == 0 {
		return fmt.Errorf("status %d is documented with a body, but the handler returned none", status)
	}
	return s.checkBody("response body", media, ptr, contentType, body)
}

func (s *Spec) checkBody(what string, media map[string]any, ptr, contentType string, body []byte) error {
	got, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("%s has no usable Content-Type (%q)", what, contentType)
	}
	if _, ok := media[got]; !ok {
		return fmt.Errorf("%s is %s, which is not documented", what, describe(contentType, body))
	}
	if got != jsonType {
		return nil // only the media type of files and text is checked
	}
	return s.checkSchema(what, ptr+"/"+escape(got)+"/schema", contentType, body)
}

func (s *Spec) checkSchema(what, ptr, contentType string, body []byte) error {
	if got, _, _ := mime.ParseMediaType(contentType); got != jsonType {
		return fmt.Errorf("%s is %s, want %s", what, describe(contentType, body), jsonType)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s is not valid JSON: %w", what, err)
	}
	// A failed object reports all its properties as undocumented, so the
	// closed schemas only run on a body that is otherwise valid.
	for _, set := range []*schemas{s.plain, s.closed} {
		schema, err := set.at(ptr)
		if err != nil {
			return err
		}
		if err := schema.Validate(value); err != nil {
			var ve *jsonschema.ValidationError
			if errors.As(err, &ve) {
				return fmt.Errorf("%s does not match its schema:\n  %s", what, strings.Join(leaves(ve), "\n  "))
			}
			return err
		}
	}
	return nil
}

func describe(contentType string, body []byte) string {
	if len(body) > 120 {
		body = append(body[:120:120], "..."...)
	}
	return fmt.Sprintf("%q (%s)", contentType, body)
}

// leaves flattens a validation error into its causes, one line per cause.
func leaves(e *jsonschema.ValidationError) []string {
	if len(e.Causes) == 0 {
		if _, ok := e.ErrorKind.(*kind.FalseSchema); ok {
			return []string{"at '/" + strings.Join(e.InstanceLocation, "/") + "': not documented"}
		}
		msg := e.Error()
		if i := strings.LastIndex(msg, "\n- "); i >= 0 {
			msg = msg[i+3:]
		}
		return []string{msg}
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range e.Causes {
		for _, l := range leaves(c) {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// media returns the content map of a request body or response object and its
// JSON pointer, following a reference. The map is nil when there is none.
func (s *Spec) media(node any, ptr string) (map[string]any, string) {
	obj, ptr, err := s.deref(node, ptr)
	if err != nil {
		return nil, ""
	}
	content, _ := obj["content"].(map[string]any)
	if len(content) == 0 {
		return nil, ""
	}
	return content, ptr + "/content"
}

func (s *Spec) deref(node any, ptr string) (map[string]any, string, error) {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil, ptr, errors.New("not an object")
	}
	ref, ok := obj["$ref"].(string)
	if !ok {
		return obj, ptr, nil
	}
	target, err := s.resolve(ref)
	if err != nil {
		return nil, ptr, err
	}
	return s.deref(target, strings.TrimPrefix(ref, "#"))
}

func (s *Spec) resolve(ref string) (any, error) {
	ptr, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("reference %q is not local", ref)
	}
	var cur any = s.doc
	for _, part := range strings.Split(ptr, "/") {
		obj, _ := cur.(map[string]any)
		next, ok := obj[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)]
		if !ok {
			return nil, fmt.Errorf("reference %q does not resolve", ref)
		}
		cur = next
	}
	return cur, nil
}

// at compiles the schema at a JSON pointer into the document.
func (s *schemas) at(ptr string) (*jsonschema.Schema, error) {
	if sch, ok := s.compiled[ptr]; ok {
		return sch, nil
	}
	sch, err := s.compiler.Compile(docURL + "#" + strings.NewReplacer("{", "%7B", "}", "%7D").Replace(ptr))
	if err != nil {
		return nil, fmt.Errorf("compile schema %s: %w", ptr, err)
	}
	s.compiled[ptr] = sch
	return sch, nil
}

func escape(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }

// toJSON turns decoded YAML into the value encoding/json would produce, except
// that numbers keep their Go types.
func toJSON(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = toJSON(e)
		}
		return out
	case map[any]any: // e.g. unquoted status codes
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[fmt.Sprint(k)] = toJSON(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = toJSON(e)
		}
		return out
	case nil, bool, string, int, int64, uint64, float64:
		return v
	default: // timestamps in examples
		return fmt.Sprint(v)
	}
}

func walk(v any, ptr string, visit func(ptr string, node map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		visit(ptr, v)
		for k, e := range v {
			if k != "example" && k != "examples" {
				walk(e, ptr+"/"+escape(k), visit)
			}
		}
	case []any:
		for i, e := range v {
			walk(e, ptr+"/"+strconv.Itoa(i), visit)
		}
	}
}

// closeObjects returns a copy of the document in which every place a schema is
// used rejects undocumented properties. It sets `unevaluatedProperties: false`
// where a schema is used and not where it is defined, so a component can still
// be extended through allOf.
func closeObjects(doc map[string]any) map[string]any {
	out, _ := closeIn(doc).(map[string]any)
	if components, ok := out["components"].(map[string]any); ok {
		if schemas, ok := doc["components"].(map[string]any)["schemas"].(map[string]any); ok {
			closed := make(map[string]any, len(schemas))
			for name, sch := range schemas {
				closed[name] = closeSchema(sch, false)
			}
			components["schemas"] = closed
		}
	}
	return out
}

// closeIn copies non-schema parts of the document and closes each "schema".
func closeIn(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			if k == "schema" {
				out[k] = closeSchema(e, true)
			} else {
				out[k] = closeIn(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = closeIn(e)
		}
		return out
	default:
		return v
	}
}

func closeSchema(v any, closed bool) any {
	sch, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(sch)+1)
	for k, e := range sch {
		switch k {
		case "properties":
			props, _ := e.(map[string]any)
			m := make(map[string]any, len(props))
			for name, p := range props {
				m[name] = closeSchema(p, true)
			}
			out[k] = m
		case "items", "additionalProperties":
			out[k] = closeSchema(e, true)
		case "allOf", "anyOf", "oneOf":
			list, _ := e.([]any)
			l := make([]any, len(list))
			for i, member := range list {
				l[i] = closeSchema(member, false)
			}
			out[k] = l
		default:
			out[k] = e
		}
	}
	if closed && describesObject(sch) {
		if _, set := out["unevaluatedProperties"]; !set {
			out["unevaluatedProperties"] = false
		}
	}
	return out
}

// describesObject reports whether sch constrains a value that may be an
// object. A schema without any type accepts everything and stays open.
func describesObject(sch map[string]any) bool {
	for _, k := range []string{"$ref", "properties", "allOf", "anyOf", "oneOf"} {
		if _, ok := sch[k]; ok {
			return true
		}
	}
	switch t := sch["type"].(type) {
	case string:
		return t == "object"
	case []any:
		return slices.Contains(t, any("object"))
	}
	return false
}
