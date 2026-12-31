package main

import (
	"math"
	"strings"

	"metalfile-mcp/internal/jsval"
	"metalfile-mcp/internal/yaml"
)

// The old server's error replies are the issue lists of zod: the SDK validates
// protocol messages with zod 4 and the tools declare zod 3 schemas. This file
// reproduces both, for the schemas in use.

type undefinedType struct{}

// undefined is a property that is not there.
var undefined = undefinedType{}

func property(o *jsval.Object, k string) any {
	if v, ok := o.Get(k); ok {
		return v
	}
	return undefined
}

func typeName(v any) string {
	switch x := v.(type) {
	case undefinedType:
		return "undefined"
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		if math.IsNaN(x) {
			return "nan"
		}
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case *yaml.Date:
		return "date"
	case *yaml.Set:
		return "set"
	case *yaml.Map:
		return "map"
	case *yaml.Symbol:
		return "symbol"
	}
	return "object"
}

// --- zod 4: protocol messages ---

type schema func(v any, path []any, issues *[]any)

func validate(s schema, v any, path []any) []any {
	var issues []any
	s(v, path, &issues)
	return issues
}

func sub(path []any, key any) []any { return append(append([]any{}, path...), key) }

func invalidType4(expected string, v any, path []any) *jsval.Object {
	issue := jsval.NewObject("expected", expected, "code", "invalid_type")
	if f, ok := v.(float64); ok && expected == "number" && math.IsInf(f, 0) {
		issue.Set("received", "Infinity")
	}
	issue.Set("path", path)
	issue.Set("message", "Invalid input: expected "+expected+", received "+typeName(v))
	return issue
}

func primitive(expected string, ok func(any) bool) schema {
	return func(v any, path []any, issues *[]any) {
		if !ok(v) {
			*issues = append(*issues, invalidType4(expected, v, path))
		}
	}
}

var (
	str4    = primitive("string", func(v any) bool { _, ok := v.(string); return ok })
	bool4   = primitive("boolean", func(v any) bool { _, ok := v.(bool); return ok })
	number4 = primitive("number", func(v any) bool { f, ok := v.(float64); return ok && !math.IsInf(f, 0) })
)

func optional(s schema) schema {
	return func(v any, path []any, issues *[]any) {
		if v != any(undefined) {
			s(v, path, issues)
		}
	}
}

type field struct {
	name string
	s    schema
}

func object(fields ...field) schema {
	return func(v any, path []any, issues *[]any) {
		o, ok := v.(*jsval.Object)
		if !ok {
			*issues = append(*issues, invalidType4("object", v, path))
			return
		}
		for _, f := range fields {
			f.s(property(o, f.name), sub(path, f.name), issues)
		}
	}
}

func record(value schema) schema {
	return func(v any, path []any, issues *[]any) {
		o, ok := v.(*jsval.Object)
		if !ok {
			*issues = append(*issues, invalidType4("record", v, path))
			return
		}
		for _, k := range o.Keys() {
			if k != "__proto__" {
				value(property(o, k), sub(path, k), issues)
			}
		}
	}
}

func array(item schema) schema {
	return func(v any, path []any, issues *[]any) {
		a, ok := v.([]any)
		if !ok {
			*issues = append(*issues, invalidType4("array", v, path))
			return
		}
		for i, x := range a {
			item(x, sub(path, i), issues)
		}
	}
}

func both(a, b schema) schema {
	return func(v any, path []any, issues *[]any) {
		a(v, path, issues)
		b(v, path, issues)
	}
}

func unknown(any, []any, *[]any) {}

// anyObject accepts objects and arrays: zod's z.custom with a typeof check.
func anyObject(v any, path []any, issues *[]any) {
	switch v.(type) {
	case *jsval.Object, []any:
	default:
		*issues = append(*issues, jsval.NewObject("code", "custom", "path", path, "message", "Invalid input"))
	}
}

func theme(v any, path []any, issues *[]any) {
	if v != "light" && v != "dark" {
		*issues = append(*issues, jsval.NewObject("code", "invalid_value", "values", []any{"light", "dark"},
			"path", path, "message", `Invalid option: expected one of "light"|"dark"`))
	}
}

func elicitation(v any, path []any, issues *[]any) {
	// An empty object is read as {form: {}}.
	if o, ok := v.(*jsval.Object); ok && o.Len() == 0 {
		return
	}
	both(
		object(
			field{"form", optional(both(object(field{"applyDefaults", optional(bool4)}), record(unknown)))},
			field{"url", optional(anyObject)},
		),
		record(unknown),
	)(v, path, issues)
}

var (
	optionalObject = optional(anyObject)

	clientCapabilities = object(
		field{"experimental", optional(record(anyObject))},
		field{"sampling", optional(object(field{"context", optionalObject}, field{"tools", optionalObject}))},
		field{"elicitation", optional(elicitation)},
		field{"roots", optional(object(field{"listChanged", optional(bool4)}))},
		field{"tasks", optional(object(
			field{"list", optionalObject},
			field{"cancel", optionalObject},
			field{"requests", optional(object(
				field{"sampling", optional(object(field{"createMessage", optionalObject}))},
				field{"elicitation", optional(object(field{"create", optionalObject}))},
			))},
		))},
	)

	implementation = object(
		field{"name", str4},
		field{"title", optional(str4)},
		field{"icons", optional(array(object(
			field{"src", str4},
			field{"mimeType", optional(str4)},
			field{"sizes", optional(array(str4))},
			field{"theme", optional(theme)},
		)))},
		field{"version", str4},
		field{"websiteUrl", optional(str4)},
		field{"description", optional(str4)},
	)

	initializeParams = object(
		field{"protocolVersion", str4},
		field{"capabilities", clientCapabilities},
		field{"clientInfo", implementation},
	)
	pingParams      = optional(object())
	listToolsParams = optional(object(field{"cursor", optional(str4)}))
	callToolParams  = object(
		field{"task", optional(object(field{"ttl", optional(number4)}))},
		field{"name", str4},
		field{"arguments", optional(record(unknown))},
	)
	// emptyInput is the schema of the tools that take no arguments.
	emptyInput = object()
)

// --- zod 3: tool input ---

type checker struct{ issues []any }

func (c *checker) invalidType(expected string, v any, path []any) {
	received := typeName(v)
	message := "Expected " + expected + ", received " + received
	if v == any(undefined) {
		message = "Required"
	}
	c.issues = append(c.issues, jsval.NewObject("code", "invalid_type", "expected", expected,
		"received", received, "path", path, "message", message))
}

func (c *checker) tooSmall(kind, message string, path []any) {
	c.issues = append(c.issues, jsval.NewObject("code", "too_small", "minimum", 1, "type", kind,
		"inclusive", true, "exact", false, "message", message, "path", path))
}

func (c *checker) str(v any, path []any) {
	if _, ok := v.(string); !ok {
		c.invalidType("string", v, path)
	}
}

// nonEmpty is z.string().min(1).
func (c *checker) nonEmpty(v any, path []any) {
	s, ok := v.(string)
	if !ok {
		c.invalidType("string", v, path)
	} else if s == "" {
		c.tooSmall("string", "String must contain at least 1 character(s)", path)
	}
}

func (c *checker) stringList(v any, path []any) {
	a, ok := v.([]any)
	if !ok {
		c.invalidType("array", v, path)
		return
	}
	for i, x := range a {
		c.nonEmpty(x, sub(path, i))
	}
}

// passthrough builds zod's output object: the schema's keys first, in schema
// order, then the unknown keys in input order.
func passthrough(in *jsval.Object, parsed map[string]any, shape ...string) *jsval.Object {
	out := jsval.NewObject()
	known := map[string]bool{}
	for _, k := range shape {
		known[k] = true
		if v, ok := parsed[k]; ok {
			out.Set(k, v)
		} else if v, ok := in.Get(k); ok {
			out.Set(k, v)
		}
	}
	for _, k := range in.Keys() {
		if !known[k] && k != "__proto__" {
			v, _ := in.Get(k)
			out.Set(k, v)
		}
	}
	return out
}

func (c *checker) pkg(v any, path []any) any {
	o := asObject(v)
	if o == nil {
		c.invalidType("object", v, path)
		return v
	}
	for _, k := range []string{"name", "version", "architecture"} {
		c.nonEmpty(property(o, k), sub(path, k))
	}
	parsed := map[string]any{}
	if d := property(o, "depends"); d == any(undefined) {
		parsed["depends"] = []any{}
	} else {
		c.stringList(d, sub(path, "depends"))
	}
	c.nonEmpty(property(o, "description"), sub(path, "description"))
	return passthrough(o, parsed, "name", "version", "architecture", "depends", "description")
}

func (c *checker) files(v any, path []any) any {
	a, ok := v.([]any)
	if !ok {
		c.invalidType("array", v, path)
		return v
	}
	if len(a) == 0 {
		c.tooSmall("array", "files must contain at least one entry", path)
	}
	out := make([]any, len(a))
	for i, x := range a {
		o := asObject(x)
		if o == nil {
			c.invalidType("object", x, sub(path, i))
			continue
		}
		c.nonEmpty(property(o, "src"), append(sub(path, i), "src"))
		c.nonEmpty(property(o, "dest"), append(sub(path, i), "dest"))
		out[i] = passthrough(o, nil, "src", "dest")
	}
	return out
}

// asObject returns v as zod sees an object. A buffer from a !!binary tag counts
// as an object with none of the properties the schemas look for.
func asObject(v any) *jsval.Object {
	switch x := v.(type) {
	case *jsval.Object:
		return x
	case *yaml.Binary:
		return jsval.NewObject()
	}
	return nil
}

// manifest checks the fields that the metalfile and write schemas share.
func (c *checker) manifest(o *jsval.Object, parsed map[string]any) {
	parsed["package"] = c.pkg(property(o, "package"), []any{"package"})
	parsed["files"] = c.files(property(o, "files"), []any{"files"})
	if v := property(o, "conffiles"); v != any(undefined) {
		c.stringList(v, []any{"conffiles"})
	}
	if v := property(o, "postinst"); v != any(undefined) {
		c.str(v, []any{"postinst"})
	}
}

// parseMetalfile is metalfileSchema.safeParse.
func parseMetalfile(v any) (*jsval.Object, []any) {
	c := &checker{}
	o := asObject(v)
	if o == nil {
		c.invalidType("object", v, []any{})
		return nil, c.issues
	}
	parsed := map[string]any{}
	c.manifest(o, parsed)
	return passthrough(o, parsed, "package", "files", "conffiles", "postinst"), c.issues
}

// parseInput is safeParse of a tool's input schema; write selects
// writeInputSchema over validateInputSchema.
func parseInput(v any, write bool) (*jsval.Object, []any) {
	c := &checker{}
	o, ok := v.(*jsval.Object)
	if !ok {
		c.invalidType("object", v, []any{})
		return nil, c.issues
	}
	parsed := map[string]any{}
	if p := property(o, "path"); p == any(undefined) {
		parsed["path"] = "Metalfile.yml"
	} else {
		c.nonEmpty(p, []any{"path"})
	}
	if !write {
		if x := property(o, "content"); x != any(undefined) {
			c.str(x, []any{"content"})
		}
		return passthrough(o, parsed, "path", "content"), c.issues
	}
	switch b := property(o, "overwrite"); b.(type) {
	case undefinedType:
		parsed["overwrite"] = true
	case bool:
	default:
		c.invalidType("boolean", b, []any{"overwrite"})
	}
	c.manifest(o, parsed)
	return passthrough(o, parsed, "path", "overwrite", "package", "files", "conffiles", "postinst"), c.issues
}

// formatIssues is the old server's formatZodError.
func formatIssues(issues []any) string {
	lines := make([]string, len(issues))
	for i, x := range issues {
		issue := x.(*jsval.Object)
		var parts []string
		for _, p := range property(issue, "path").([]any) {
			if n, ok := p.(int); ok {
				parts = append(parts, jsval.FormatNumber(float64(n)))
			} else {
				parts = append(parts, p.(string))
			}
		}
		path := strings.Join(parts, ".")
		if path == "" {
			path = "(root)"
		}
		lines[i] = "- " + path + ": " + property(issue, "message").(string)
	}
	return strings.Join(lines, "\n")
}
