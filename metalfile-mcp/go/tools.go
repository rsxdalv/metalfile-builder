package main

import (
	_ "embed"
	"strconv"

	"metalfile-mcp/internal/jsval"
	"metalfile-mcp/internal/yaml"
)

// Replies that never change, captured from the Node server.
var (
	//go:embed static/tools_list.json
	toolsList string
	//go:embed static/suggest_prompt.json
	suggestPrompt string
	//go:embed static/action_info.json
	actionInfo string
)

func textResult(text string) string {
	return `{"content":[{"type":"text","text":` + jsval.Quote(text) + `}]}`
}

func errorResult(text string) string {
	return `{"content":[{"type":"text","text":` + jsval.Quote(text) + `}],"isError":true}`
}

func invalidParams(message string) string { return errorResult("MCP error -32602: " + message) }

// prototypeNames are the names the SDK finds on every JavaScript object, and so
// reports as disabled tools rather than unknown ones.
var prototypeNames = map[string]bool{
	"constructor": true, "__proto__": true, "toString": true, "toLocaleString": true, "valueOf": true,
	"hasOwnProperty": true, "isPrototypeOf": true, "propertyIsEnumerable": true,
	"__defineGetter__": true, "__defineSetter__": true, "__lookupGetter__": true, "__lookupSetter__": true,
}

// callTool returns the result of tools/call, or "" for no reply at all.
func callTool(params *jsval.Object) string {
	name := property(params, "name").(string)
	// The SDK copies arguments without any "__proto__" key.
	args := property(params, "arguments")
	if o, ok := args.(*jsval.Object); ok {
		args = passthrough(o, nil)
	}
	invalidArguments := func(issues []any) string {
		return invalidParams("Input validation error: Invalid arguments for tool " + name + ": " + jsval.Stringify(issues, "  "))
	}
	switch name {
	case "validate_metalfile":
		input, issues := parseInput(args, false)
		if len(issues) > 0 {
			return invalidArguments(issues)
		}
		return validateMetalfile(input)
	case "write_metalfile":
		input, issues := parseInput(args, true)
		if len(issues) > 0 {
			return invalidArguments(issues)
		}
		return writeMetalfile(input)
	case "suggest_write_metalfile_prompt", "get_github_action_info":
		if issues := validate(emptyInput, args, []any{}); len(issues) > 0 {
			return invalidArguments(issues)
		}
		if name == "get_github_action_info" {
			return actionInfo
		}
		return suggestPrompt
	}
	if prototypeNames[name] {
		return invalidParams("Tool " + name + " disabled")
	}
	return invalidParams("Tool " + name + " not found")
}

func validateMetalfile(input *jsval.Object) string {
	relPath := property(input, "path").(string)
	content, _ := property(input, "content").(string)
	fullPath, err := resolvePath(relPath)
	if err != nil {
		return errorResult(err.Error())
	}

	source := content
	if source == "" { // old behaviour: empty content means "read the file"
		source, err = readFile(fullPath)
		if err != nil {
			return textResult("Failed to read Metalfile at " + fullPath + ": " + err.Error())
		}
	}

	parsed, err := yaml.Parse(source)
	if err != nil {
		return textResult("YAML parse error: " + err.Error())
	}
	data, issues := parseMetalfile(parsed)
	if len(issues) > 0 {
		return textResult("Invalid Metalfile:\n" + formatIssues(issues))
	}

	label := fullPath
	if content != "" {
		label = "provided content"
	}
	summary := "Metalfile is valid.\nSource: " + label + "\n" + packageSummary(data)
	if list, _ := property(data, "conffiles").([]any); len(list) > 0 {
		summary += "\nConffiles entries: " + strconv.Itoa(len(list))
	}
	return textResult(summary)
}

func packageSummary(data *jsval.Object) string {
	pkg := property(data, "package").(*jsval.Object)
	return "Package: " + property(pkg, "name").(string) + "@" + property(pkg, "version").(string) +
		"\nFiles entries: " + strconv.Itoa(len(property(data, "files").([]any)))
}

// The old server's stack overflowed while turning deeply nested input into YAML,
// at about 1190 nested arrays or half as many nested objects.
const maxNestingCost = 1192

// nestingCost stops descending once limit is passed.
func nestingCost(v any, limit int) int {
	cost, children := 0, []any(nil)
	switch x := v.(type) {
	case []any:
		cost, children = 1, x
	case *jsval.Object:
		cost = 2
		for _, k := range x.Keys() {
			child, _ := x.Get(k)
			children = append(children, child)
		}
	default:
		return 0
	}
	if cost > limit {
		return cost
	}
	deepest := 0
	for _, child := range children {
		deepest = max(deepest, nestingCost(child, limit-cost))
	}
	return cost + deepest
}

func writeMetalfile(input *jsval.Object) string {
	fullPath, err := resolvePath(property(input, "path").(string))
	if err != nil {
		return errorResult(err.Error())
	}
	if property(input, "overwrite") == false && exists(fullPath) {
		return textResult("Refusing to overwrite existing file at " + fullPath + "; set overwrite=true to replace.")
	}

	rest := jsval.NewObject()
	for _, k := range input.Keys() {
		if k != "path" && k != "overwrite" {
			rest.Set(k, property(input, k))
		}
	}
	data, _ := parseMetalfile(rest) // cannot fail: the input has been checked
	if nestingCost(data, maxNestingCost) > maxNestingCost {
		return errorResult("Maximum call stack size exceeded")
	}
	text := yaml.Stringify(data)

	switch err := writeFile(fullPath, text); {
	case err == errNoReply:
		return ""
	case err != nil:
		return errorResult(err.Error())
	}
	return textResult("Wrote Metalfile to " + fullPath + "\n" + packageSummary(data))
}
