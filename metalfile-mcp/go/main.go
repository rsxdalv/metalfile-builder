// Command metalfile-mcp is the Go port of metalfile-mcp/src/index.ts: an MCP
// server on stdio. It aims to answer byte for byte as the Node server does,
// including its quirks; see README.md for what differs.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"syscall"

	"metalfile-mcp/internal/jsval"
)

func main() {
	signal.Ignore(syscall.SIGPIPE) // report a closed stdout as an error instead
	fmt.Fprintln(os.Stderr, "metalfile-mcp server running on stdio")
	if err := serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "Server error:", err)
		os.Exit(1)
	}
}

// serve answers newline-delimited JSON-RPC messages, one at a time. A final
// line without a newline is ignored, and so is anything that is not a valid
// message.
func serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		line = bytes.TrimSuffix(line[:len(line)-1], []byte("\r"))
		if reply := handle(jsval.DecodeUTF8(line)); reply != "" {
			if _, err := io.WriteString(out, reply+"\n"); err != nil {
				return err
			}
		}
	}
}

const (
	codeMethodNotFound = -32601
	codeInternalError  = -32603
)

func success(id any, result string) string {
	return `{"result":` + result + `,"jsonrpc":"2.0","id":` + jsval.Stringify(id, "") + `}`
}

func failure(id any, code int, message string) string {
	return `{"jsonrpc":"2.0","id":` + jsval.Stringify(id, "") + `,"error":{"code":` + fmt.Sprint(code) +
		`,"message":` + jsval.Quote(message) + `}}`
}

func isSafeInteger(v any) bool {
	f, ok := v.(float64)
	return ok && f == math.Trunc(f) && math.Abs(f) <= 1<<53-1
}

func isStringOrInt(v any) bool {
	_, ok := v.(string)
	return ok || isSafeInteger(v)
}

// validMeta is the _meta check the SDK applies to every incoming message.
func validMeta(params *jsval.Object) bool {
	v, ok := params.Get("_meta")
	if !ok {
		return true
	}
	meta, ok := v.(*jsval.Object)
	if !ok {
		return false
	}
	if token, ok := meta.Get("progressToken"); ok && !isStringOrInt(token) {
		return false
	}
	if v, ok := meta.Get("io.modelcontextprotocol/related-task"); ok {
		task, ok := v.(*jsval.Object)
		if !ok {
			return false
		}
		id, _ := task.Get("taskId")
		if _, ok := id.(string); !ok {
			return false
		}
	}
	return true
}

type request struct {
	id        any
	method    string
	params    *jsval.Object // nil when absent
	hasParams bool
}

// parseRequest returns the request on a line. Notifications and responses from
// the client never get a reply, so they are rejected along with invalid lines.
func parseRequest(line string) (request, bool) {
	var req request
	v, err := jsval.Parse(line)
	if err != nil {
		return req, false
	}
	msg, ok := v.(*jsval.Object)
	if !ok {
		return req, false
	}
	for _, k := range msg.Keys() {
		switch k {
		case "jsonrpc", "id", "method", "params":
		default:
			return req, false
		}
	}
	version, _ := msg.Get("jsonrpc")
	id, hasID := msg.Get("id")
	method, _ := msg.Get("method")
	name, isString := method.(string)
	if version != "2.0" || !hasID || !isStringOrInt(id) || !isString {
		return req, false
	}
	req.id, req.method = id, name
	if p, ok := msg.Get("params"); ok {
		params, ok := p.(*jsval.Object)
		if !ok || !validMeta(params) {
			return req, false
		}
		req.params, req.hasParams = params, true
	}
	return req, true
}

var handlers = map[string]struct {
	schema schema
	handle func(params *jsval.Object) string
}{
	"initialize": {initializeParams, initialize},
	"ping":       {pingParams, func(*jsval.Object) string { return "{}" }},
	"tools/list": {listToolsParams, func(*jsval.Object) string { return toolsList }},
	"tools/call": {callToolParams, callTool},
}

func handle(line string) (reply string) {
	req, ok := parseRequest(line)
	if !ok {
		return ""
	}
	// A bug in the port must not take the server down with the request.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(os.Stderr, "Server error:", r)
			reply = failure(req.id, codeInternalError, "Internal error")
		}
	}()
	h, ok := handlers[req.method]
	if !ok {
		return failure(req.id, codeMethodNotFound, "Method not found")
	}
	// A valid params.task asks for a task, which this server never supported.
	if req.hasParams && isTaskRequest(req.params) {
		return failure(req.id, codeInternalError, "Server does not support task creation (required for "+req.method+")")
	}
	var params any = undefined
	if req.hasParams {
		params = req.params
	}
	if issues := validate(h.schema, params, []any{"params"}); len(issues) > 0 {
		return failure(req.id, codeInternalError, jsval.Stringify(issues, "  "))
	}
	result := h.handle(req.params)
	if result == "" {
		return ""
	}
	return success(req.id, result)
}

func isTaskRequest(params *jsval.Object) bool {
	v, ok := params.Get("task")
	if !ok {
		return false
	}
	task, ok := v.(*jsval.Object)
	if !ok {
		return false
	}
	ttl, ok := task.Get("ttl")
	if !ok {
		return true
	}
	f, ok := ttl.(float64)
	return ok && !math.IsInf(f, 0)
}

func initialize(params *jsval.Object) string {
	requested, _ := params.Get("protocolVersion")
	version := "2025-11-25"
	for _, v := range []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05", "2024-10-07"} {
		if requested == v {
			version = v
		}
	}
	return `{"protocolVersion":` + jsval.Quote(version) +
		`,"capabilities":{"tools":{"listChanged":true}},"serverInfo":{"name":"metalfile-mcp","version":"1.0.0"}}`
}
