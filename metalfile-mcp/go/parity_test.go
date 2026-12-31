package main

// Parity tests: the Node server and the Go server get the same requests, in the
// same directory, and must give the same bytes and leave the same files.
//
//	(cd .. && npm ci)
//	go test ./...
//
// They are skipped when the Node server's dependencies are not installed.
// PARITY_N sets the number of random cases and PARITY_SEED their seed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"metalfile-mcp/internal/jsval"
)

func envInt(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

type servers struct {
	node, gobin, dir string
}

func setup(t *testing.T) servers {
	t.Helper()
	index, _ := filepath.Abs("../src/index.ts")
	if _, err := os.Stat("../node_modules/@modelcontextprotocol/sdk"); err != nil {
		t.Skip("Node dependencies not installed (run npm ci in metalfile-mcp)")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "metalfile-mcp")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return servers{node: index, gobin: bin, dir: filepath.Join(tmp, "work")}
}

// fixtures are the files both servers start with.
func fixtures(t *testing.T, dir string) {
	t.Helper()
	os.RemoveAll(dir)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "adir"), 0o755))
	write := func(name, content string, mode os.FileMode) {
		must(os.WriteFile(filepath.Join(dir, name), []byte(content), mode))
	}
	write("afile", "", 0o644)
	write("ro", "old", 0o400)
	write("good.yml", "package:\n  name: a\n  version: '1'\n  architecture: all\n  depends: [x]\n  description: d\nfiles:\n  - {src: a, dest: /a}\nconffiles: [/a]\n", 0o644)
	write("bom.yml", "\ufeffpackage: 1\n", 0o644)
	write("crlf.yml", "package:\r\n  name: a\r\n  version: '1'\r\n  architecture: all\r\n  description: |\r\n    d\r\n    e\r\nfiles:\r\n- src: a\r\n  dest: b\r\n", 0o644)
	write("badutf8.yml", "package:\n  name: \xff\xfe\xe2\x82\n  version: \xed\xa0\x80x\n  architecture: all\n  description: d\nfiles: [{src: a, dest: b}]\n", 0o644)
	must(os.Symlink("loop", filepath.Join(dir, "loop")))
	must(os.Symlink("nowhere", filepath.Join(dir, "dangle")))
}

func run(t *testing.T, dir string, input []byte, name string, args ...string) map[string][]string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, tail(stderr.String()))
		}
	case <-time.After(5 * time.Minute):
		cmd.Process.Kill()
		t.Fatalf("%s: timed out", name)
	}
	if !strings.HasPrefix(stderr.String(), "metalfile-mcp server running on stdio\n") {
		t.Errorf("%s: unexpected start of stderr: %q", name, tail(stderr.String()))
	}
	// Node answers out of order, so replies are grouped by their id.
	replies := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var m struct{ ID json.RawMessage }
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%s: bad reply %q", name, line)
		}
		replies[string(m.ID)] = append(replies[string(m.ID)], line)
	}
	for _, r := range replies {
		sort.Strings(r)
	}
	return replies
}

func tail(s string) string {
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}

func snapshot(dir string) map[string]string {
	files := map[string]string{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		content := ""
		if info.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			content = string(b)
		}
		files[rel] = info.Mode().String() + " " + content
		return nil
	})
	return files
}

// compare feeds input to both servers. describe names the request with an id.
func compare(t *testing.T, s servers, input []byte, describe map[string]string) {
	t.Helper()
	fixtures(t, s.dir)
	node := run(t, s.dir, input, "node", s.node)
	nodeFiles := snapshot(s.dir)
	fixtures(t, s.dir)
	port := run(t, s.dir, input, s.gobin)
	portFiles := snapshot(s.dir)

	failures := 0
	report := func(format string, args ...any) {
		if failures++; failures <= 15 {
			t.Errorf(format, args...)
		}
	}
	for _, key := range keys(node, port) {
		a, b := strings.Join(node[key], "\n"), strings.Join(port[key], "\n")
		if a != b {
			report("id %s differs\nrequest: %s\nnode: %s\ngo:   %s", key, describe[key], a, b)
		}
	}
	for _, name := range keys(nodeFiles, portFiles) {
		a, aok := nodeFiles[name]
		b, bok := portFiles[name]
		if a != b || aok != bok {
			report("file %q differs\nnode: %v %q\ngo:   %v %q", name, aok, a, bok, b)
		}
	}
	if failures > 0 {
		t.Errorf("%d differences in total", failures)
	}
	t.Logf("%d replies and %d files compared", len(node), len(nodeFiles))
}

func keys[V any](a, b map[string]V) []string {
	all := map[string]bool{}
	for k := range a {
		all[k] = true
	}
	for k := range b {
		all[k] = true
	}
	var out []string
	for k := range all {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type batch struct {
	input    bytes.Buffer
	describe map[string]string
	next     int
}

func (b *batch) raw(line string) {
	b.input.WriteString(line)
	b.input.WriteByte('\n')
}

// add sends a request; rest is the JSON after the id.
func (b *batch) add(rest string) {
	if b.describe == nil {
		b.describe = map[string]string{}
		b.next = 1000
	}
	b.next++
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, b.next, rest)
	b.describe[strconv.Itoa(b.next)] = line
	b.raw(line)
}

func (b *batch) tool(name, arguments string) {
	b.add(`"method":"tools/call","params":{"name":` + jsval.Quote(name) + `,"arguments":` + arguments + `}`)
}

func (b *batch) validate(content string) {
	b.tool("validate_metalfile", `{"content":`+jsval.Quote(content)+`}`)
}

func TestProtocolParity(t *testing.T) {
	s := setup(t)
	var b batch
	b.add(`"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`)
	b.raw(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	b.raw(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":0}}`)
	for _, v := range []string{"2025-11-25", "2025-03-26", "2024-11-05", "2024-10-07", "1", ""} {
		b.add(`"method":"initialize","params":{"protocolVersion":"` + v + `","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`)
	}
	init := func(over string) {
		b.add(`"method":"initialize","params":{"protocolVersion":"1","capabilities":{},"clientInfo":{"name":"a","version":"1"},` + over + `}`)
	}
	for _, over := range []string{
		`"_meta":{"progressToken":1.5}`, `"_meta":5`, `"_meta":{"io.modelcontextprotocol/related-task":{}}`,
		`"protocolVersion":3`, `"protocolVersion":1e400`, `"capabilities":[]`, `"capabilities":{"experimental":{"a":1,"b":{},"c":[]}}`,
		`"capabilities":{"experimental":[]}`, `"capabilities":{"experimental":{"__proto__":1}}`,
		`"capabilities":{"sampling":{"context":1,"tools":"x"}}`, `"capabilities":{"sampling":null}`,
		`"capabilities":{"elicitation":5}`, `"capabilities":{"elicitation":[]}`, `"capabilities":{"elicitation":{}}`,
		`"capabilities":{"elicitation":{"form":1,"url":2}}`, `"capabilities":{"elicitation":{"form":{"applyDefaults":"y"}}}`,
		`"capabilities":{"elicitation":null}`, `"capabilities":{"elicitation":{"form":[]}}`, `"capabilities":{"elicitation":{"url":[]}}`,
		`"capabilities":{"elicitation":{"other":1}}`, `"capabilities":{"roots":{"listChanged":1}}`,
		`"capabilities":{"tasks":{"list":1,"cancel":null,"requests":{"sampling":{"createMessage":1},"elicitation":2}}}`,
		`"capabilities":{"tasks":[]}`,
		`"clientInfo":{"name":1,"title":2,"version":3,"websiteUrl":4,"description":5,"icons":[{"mimeType":1,"sizes":[1],"theme":"z"},3]}`,
		`"clientInfo":{"name":"a","version":"1","icons":{}}`, `"clientInfo":null`,
	} {
		init(over)
	}
	for _, method := range []string{"initialize", "ping", "tools/list", "tools/call", "resources/list", "prompts/list", "logging/setLevel", "toString", ""} {
		b.add(`"method":"` + method + `"`)
		for _, params := range []string{`{}`, `{"task":{}}`, `{"task":{"ttl":1}}`, `{"task":{"ttl":1e400}}`, `{"task":{"ttl":"a"}}`,
			`{"task":5}`, `{"cursor":5}`, `{"cursor":"a"}`, `{"_meta":{"progressToken":"a"}}`, `{"__proto__":1}`} {
			b.add(`"method":"` + method + `","params":` + params)
		}
	}
	for _, params := range []string{`{"name":"x","arguments":[]}`, `{"name":"x","arguments":null}`, `{"name":1,"arguments":"s","task":5}`,
		`{"name":"x","_meta":{"progressToken":true}}`, `{"name":""}`} {
		b.add(`"method":"tools/call","params":` + params)
	}
	for _, name := range []string{"validate_metalfile", "write_metalfile", "suggest_write_metalfile_prompt", "get_github_action_info",
		"nope", "toString", "constructor", "__proto__", "hasOwnProperty", "valueOf", "é \u2028\" <>&"} {
		b.add(`"method":"tools/call","params":{"name":` + jsval.Quote(name) + `}`)
		b.tool(name, `{}`)
		b.tool(name, `{"__proto__":{"path":"x"},"extra":1}`)
	}
	for _, line := range []string{
		``, `garbage`, `null`, `1`, `"x"`, `{}`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`,
		"   {\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"ping\"}  ", "\ufeff" + `{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}` + "\r", `{"jsonrpc":"2.0","id":1e2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2.0,"method":"ping"}`, `{"jsonrpc":"2.0","id":-0,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`, `{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":-9007199254740991,"method":"ping"}`, `{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":"\ud800\u2028\u0007/<>é😀","method":"ping"}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping","extra":1}`, `{"jsonrpc":"2.0","id":6,"method":"ping","__proto__":1}`,
		`{"jsonrpc":"1.0","id":7,"method":"ping"}`, `{"jsonrpc":"2.0","id":8,"method":"ping","params":[]}`,
		`{"jsonrpc":"2.0","id":9,"method":"ping","params":null}`, `{"jsonrpc":"2.0","id":10,"result":{}}`,
		`{"jsonrpc":"2.0","id":11,"error":{"code":1,"message":"x"}}`, `{"jsonrpc":"2.0","id":12,"method":"ping",}`,
		`{"jsonrpc":"2.0","id":13,"method":"ping","method":"tools/list"}`, `{"jsonrpc":"2.0","id":14,"method":"ping"}{}`,
		`{"jsonrpc":"2.0","id":15,"method":"ping","params":{"x":01}}`, `{"jsonrpc":"2.0","id":16,"method":"ping","params":{"x":"` + "\t" + `"}}`,
		"{\"jsonrpc\":\"2.0\",\"id\":\"\xff\xe2\x82\",\"method\":\"ping\"}",
	} {
		b.raw(line)
	}
	b.input.WriteString(`{"jsonrpc":"2.0","id":99,"method":"ping"}`) // no newline: ignored
	compare(t, s, b.input.Bytes(), b.describe)
}

const goodPackage = `{"name":"a","version":"1","architecture":"all","description":"d"}`
const goodFiles = `[{"src":"a","dest":"/b"}]`

func TestToolParity(t *testing.T) {
	s := setup(t)
	var b batch
	validate := func(args string) { b.tool("validate_metalfile", args) }
	for _, p := range []string{"nope", "adir", "afile", "afile/x", "loop", "dangle", `a\u0000b`, `\u0000'\"`, strings.Repeat("x", 300),
		strings.Repeat("y", 90) + `\u0000\n\t\u007f`, "good.yml", "bom.yml", "crlf.yml", "badutf8.yml", "./adir/../good.yml",
		"good.yml/", "//dev/null", `\ud800`, "é😀"} {
		validate(`{"path":"` + p + `"}`)
		validate(`{"path":"` + p + `","content":""}`)
	}
	for _, args := range []string{`{}`, `{"content":""}`, `{"path":""}`, `{"path":null}`, `{"path":1,"content":2}`, `{"content":null}`,
		`{"content":"x","path":"nope"}`, `{"content":" "}`} {
		validate(args)
	}

	write := func(path, extra string) {
		b.tool("write_metalfile", `{"path":"`+path+`","package":`+goodPackage+`,"files":`+goodFiles+extra+`}`)
	}
	for _, p := range []string{"new.yml", "adir", "afile/x", "afile/x/y/z", `a\u0000b`, `d\u0000/b`, "loop", "loop/x", "loop/a/b",
		"dangle/a", "dangle/a/b", strings.Repeat("x", 300), strings.Repeat("x", 300) + "/y", "/dev/full", "/dev/null/a/b", "/proc/x",
		"/sys/newdir", "/", "..", "ok/./deep/../f.yml", "afile/", `\ud800.yml`, "é/😀.yml", "adir/q/r/s.yml"} {
		write(p, "")
	}
	for _, p := range []string{"ro", "adir", "afile/", "dangle", "nope2", `a\u0000c`, "good.yml"} {
		write(p, `,"overwrite":false`)
	}
	for _, args := range []string{
		`{}`, `{"package":1,"files":2}`, `{"package":null,"files":null}`, `{"package":{},"files":[]}`,
		`{"package":{"name":"","version":1,"architecture":null,"depends":["",2],"description":"d"},"files":[],"conffiles":"x","postinst":3,"path":5,"overwrite":"no"}`,
		`{"package":` + goodPackage + `,"files":[1,{},{"src":"","dest":[]},null]}`,
		`{"package":{"name":"a","version":"1","architecture":"all","depends":"x","description":"d"},"files":` + goodFiles + `,"conffiles":[1,""],"postinst":null}`,
		`{"path":"num.yml","package":{"name":"a","version":"1","architecture":"all","description":"d","x":[1e400,-1e400,-0,0,1.5e-7,1e21,123456789012345678,0.1,-5,100,true,false,null,[],{},[[1,2],[{}]],{"a":{"b":[]}}]},"files":` + goodFiles + `}`,
		`{"path":"ord.yml","zz":1,"10":2,"2":3,"__proto__":{"a":1},"package":{"b":{"__proto__":1,"c":null},"__proto__":2,"9":1,"name":"a","version":"1","architecture":"all","description":"d"},"files":[{"src":"a","dest":"b","zz":{},"3":[]}],"dup":1,"dup":2}`,
		`{"path":"full.yml","conffiles":[],"postinst":"#!/bin/bash\necho \"postinst hook\"\n","prerm":"a\n\n","postrm":"  lead\n\tx","package":` + goodPackage + `,"files":` + goodFiles + `}`,
	} {
		b.tool("write_metalfile", args)
	}
	// Nesting far from the limits, where both sides behave the same.
	deep := func(n int, open, leaf, end string) string {
		return strings.Repeat(open, n) + leaf + strings.Repeat(end, n)
	}
	for i, x := range []string{deep(500, "[", "", "]"), deep(250, `{"k":`, "1", "}"), deep(3000, "[", "", "]"), deep(20000, "[", "", "]")} {
		b.tool("write_metalfile", `{"path":"deep`+strconv.Itoa(i)+`.yml","package":{"name":"a","version":"1","architecture":"all","description":"d","x":`+x+`},"files":`+goodFiles+`}`)
	}
	for _, n := range []int{500, 3000, 20000} {
		b.validate(deep(n, "[", "", "]"))
		b.validate(deep(n, "- ", "a", ""))
	}
	// Long lines: many tokens without a newline.
	b.validate("a: [" + strings.Repeat("x,", 50000) + "]")
	b.validate("a: &a 1\nb: [" + strings.Repeat("*a,", 500) + "]")
	compare(t, s, b.input.Bytes(), b.describe)
}

var yamlCases = []string{
	"", "a", "1", "~", "[]", "{}", "- a", "a: b: c", "a:\n- b\n c: d", "a: 'x", `a: "x`, "a: [1, 2", "a: {b: 1", "]", "a: }",
	"package: {}", "package: []\nfiles: {}", "package: null\nfiles: []", "a: 1\na: 2", "1: a\n0x1: b", "~: 1\nnull: 2", ".nan: 1\n.NaN: 2",
	"a: 1\n---\nb: 2", "---\n...\n", "...", "%YAML 1.1\n---\npackage: yes\nfiles: 12:30", "%YAML 1.3\n---\na", "%YAML\n---\na",
	"%TAG ! tag:x,2000:\n---\n!a b", "%FOO\n---\na", "%YAML 1.2\na: 1", "a: *x", "a: &a [*a]", "&a a: *a",
	"a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\nd: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c]",
	"package: !!binary aGk=\nfiles: !!set {a, b}", "package: !!timestamp 2020-01-02\nfiles: !!omap [a: 1]", "package: !!timestamp x",
	"files: !!omap [a: 1, a: 2]", "files: !!pairs [a: 1, a: 2]", "package: !!set {a: 1}", "package: !!map x\nfiles: !!seq {}",
	"package: !!int x\nfiles: !!str [a]", "package: !custom 1\nfiles: !!merge <<", "files: !<tag:yaml.org,2002:str> 1", "a: !e!x 1",
	"a: !%zz 1", "%YAML 1.1\n---\nbase: &b {name: x, version: y}\npackage: {<<: *b, architecture: all, description: d}\nfiles: [{src: a, dest: b}]",
	"%YAML 1.1\n---\n<<: 1", "%YAML 1.1\n---\npackage: {<<: [1]}", "package: !!float .\nfiles: 0o17", "? [a, b]\n: c", "? - a\n: b",
	"a:\n\tb: 1", "\ta: 1", "a: b\n\t", "key:\n  - value\n - bad", "- a\nb: 1", "a: 1\n- b", "a: |\n x\n  y\n\n", "a: >+\n x\n\n y\n  z\n\n\n",
	"a: |2\n    x\n", "a: |0\n x", "a: >x\n", "a: |\n\n   \n  x", "a: @x", "a: `x", "a: ,x", "a: %x", "a: \"\\q\"", "a: \"\\x4\"", "a: \"\\UFFFFFFFF\"",
	"a: \"\\ud800\"", "[a]: b", "[\n]: b", "{a: 1}: 2", "- - - a", "a: - b", "a: ? b", "[ , a ]", "[ a,, b ]", "{ , }", "[ , # x\n a ]",
	"[a: 1, b]", "{a, b: , : c}", "[ ? a : b ]", "[\"a\"\n: b]", "a: [b]c", "a: \"b\"c", "a: &x &y b", "a: !!str !!str b", "&a *a", "!t *a",
	"a: 1 # c\n# d\n", "# only a comment\n", "a:#b", "a: #b", "a : b", "? a\n? b\n: c", ": a", "a:\n: b", "--- a\n--- b", "--- |\n x",
	"--- - a", "--- a: 1", "a\nb: 1", "a: b\nc", "'a\nb': 1", "\"a\nb\": 1", "a: 'b\n\n  c  \n d'", "a: b\n\n c\n\n\n d", "x: " + strings.Repeat("é", 100) + ": y",
	strings.Repeat("a", 1100) + ": 1", "[" + strings.Repeat("a", 1100) + ": 1]", strings.Repeat("k", 90) + ": " + strings.Repeat("v", 90) + ": z",
	"package:\n  name: 😀: x", "a:\n  b:\n c: 1", "- &a\n  b\n- *a", "&a\n- b", "a: &a\nb: *a", "!!set\n? a # c\n", "files:\n  - src: a\n    dest: b\n  -\n",
}

func TestYAMLCaseParity(t *testing.T) {
	s := setup(t)
	var b batch
	for _, c := range yamlCases {
		b.validate(c)
		b.validate(c + "\n")
		b.validate(strings.ReplaceAll(c, "\n", "\r\n"))
		b.validate(manifestWith(c, c))
	}
	compare(t, s, b.input.Bytes(), b.describe)
}

// manifestWith puts fragments where the reply echoes what they parse to.
func manifestWith(name, version string) string {
	return "package:\n  name: " + name + "\n  version: " + version + "\n  architecture: all\n  description: d\nfiles:\n  - src: a\n    dest: b\n"
}

// taggedCases cover tags, directives, merge keys, comments in flow collections
// and the YAML 1.1 types, which random input rarely forms.
func taggedCases() []string {
	cases := []string{
		"a: !", "a: ! b", "!x%41 a", "!x%C3%A9 a", "!x%C3 a", "!x%FF a", "!x%ED%A0%80 a", "!!%73tr a", "!<tag:x> a", "!<!> a", "!<!!> a", "!<tag:x a", "!< a", "!<> a",
		"!! a", "!e! a", "!e!x a", "%TAG !e! tag:e,1:\n---\n!e!x a", "%TAG !e!\n---\na", "%TAG !e! a b\n---\na", "%TAG ! !x-\n---\n!y a",
		"%TAG !! tag:z,1:\n---\n!!str 1", "%YAML 1.1 1.2\n---\na", "%YAML x\n---\na", "%YAML 1.2 # c\n---\na", "%YAML 1.1\n...\na", "%YAML 1.1\n---\na\n...\n%YAML 1.2\n---\nb",
		"a\n...\n...\n", "...\na", "a\n... x", "a\n...\nb", "a # c\n... # d\n",
		"[a, # c\n b]", "[a # c\n, b]", "{a: 1, # c\n b: 2}", "[a # x\n # y\n, # z\n b]", "[a, b, # c\n]", "{? a, # c\n b}", "[[a], # c\n b]", "[a: 1 # c\n, b]", "[a: , # c\n b]",
		"[\n a\n ]", "a: [\n b\n]", "a:\n  [b] : c", "[a]\n: b", "a: [b\n]", "a: [ [\n] ]",
		"package: !!merge <<", "package: {!!merge x: {name: a}}", "? !!merge <<\n: {a: 1}", "a: &a {b: 1}\npackage: {!!merge <<: *a}", "package: {!!merge <<: [*nope]}",
		"a: !!set\n  ? b\n  ? c", "package: !!set {a: null, b}", "package: !!set [a]", "package: !!omap {a: 1}", "package: !!omap [ {a: 1, b: 2} ]", "package: !!omap [ a ]",
		"package: !!omap [ {}, {} ]", "package: !!omap [ [a]: 1, [a]: 2 ]", "package: !!pairs a", "package: !!binary |\n  aGk=\nfiles: !!binary x",
		"package: !!timestamp '2001-12-14t21:59:43.10-05:00'", "files: !!float 1\npackage: !!float 1.5", "files: !!null x\npackage: !!bool yes",
		"a: &a [1]\nb: &a [2]\npackage: *a", "&a [ *a ]", "&a {b: *a}", "a: &a !!set {x}\npackage: *a", "a: &a !!omap [x: 1]\npackage: *a",
	}
	v11 := []string{"y", "Y", "yes", "No", "on", "OFF", "0b1010", "0b_", "0x_", "012", "0_", "-0x1F", "1_000", "+12", "1.", ".", ".e5", "e5", "1e5", "1_0.5_0", "-.inf", ".NAN",
		"1:30", "-1:30:00.5", "2020-1-2", "2020-01-02 10:00:00 +5", "2020-01-02T10:00:00.123Z", "<<", "~", "", "!!int 012", "!!int x", "!!float 1:30", "!!bool y",
		"!!binary aGk=", "!!timestamp 2020-01-02", "!!timestamp no", "!!merge <<", "!!merge x", "!!set x", "!!omap x", "!!str yes", "!!null a"}
	for _, x := range v11 {
		cases = append(cases, "%YAML 1.1\n---\n"+manifestWith(x, x), "%YAML 1.1\n---\npackage: "+x+"\nfiles: ["+x+"]", "%YAML 1.1\n---\n{"+x+": 1, "+x+": 2}")
		cases = append(cases, manifestWith(x, x), "{"+x+": 1, "+x+": 2}")
	}
	for _, merge := range []string{"<<: *b", "<<: [*b, *c]", "<<: *s", "<<: {name: m}", "<<: [{<<: *c, name: z}]", "\"<<\": *b", "!!str <<: *b", "<<: *nope", "<<: [[*b]]"} {
		cases = append(cases, "%YAML 1.1\n---\nb: &b {name: a, version: v, 1: x, ~: y}\nc: &c {architecture: all, description: d}\ns: &s [*b, *c]\npackage: {"+merge+", depends: []}\nfiles: [{src: a, dest: b}]")
		cases = append(cases, "%YAML 1.1\n---\nb: &b {name: a}\nc: &c {version: v}\ns: &s [*b, *c]\npackage: !!set {"+merge+"}")
	}
	for _, n := range []int{2, 40, 200} {
		cases = append(cases, strings.Repeat("[", n)+strings.Repeat("]", n), strings.Repeat("- ", n)+"a", "package: "+strings.Repeat("{a: ", n)+strings.Repeat("}", n))
	}
	return cases
}

func TestYAMLTagParity(t *testing.T) {
	s := setup(t)
	var b batch
	for _, c := range taggedCases() {
		b.validate(c)
		b.validate(c + "\n")
	}
	compare(t, s, b.input.Bytes(), b.describe)
}

var pieces = []string{
	"a", "b", "c", "1", "0", "0x1F", "1.5", "-1", "true", "No", "null", "~", ".inf", ".NaN", "<<", "2020-01-02", "1:30",
	" ", " ", " ", " ", "  ", "\n", "\n", "\n", "\n  ", "\r\n", "\t", ":", ": ", ": ", "- ", "- ", "? ", ", ", ",", "-", "?",
	"[", "]", "{", "}", "'", "\"", "''", "\\", "\\n", "\\x41", "\\u00e9", "|", "|-", "|+", ">", ">2", "#", " # c", "&a ", "*a",
	"&b ", "*b", "!!str ", "!!int ", "!!set ", "!!omap ", "!!map ", "!!seq ", "!!null ", "!!timestamp ", "!x ", "!", "%", "@", "`",
	"---", "...", "%YAML 1.1\n---\n", "é", "😀", "\u2028", "\ufeff", "\x00", "\x07", "name", "version", "package", "files", "src", "dest",
}

func randomFragment(r *rand.Rand, max int) string {
	var sb strings.Builder
	for n := r.Intn(max) + 1; n > 0; n-- {
		sb.WriteString(pieces[r.Intn(len(pieces))])
	}
	return sb.String()
}

// randomDocument is a mostly well-formed nested document.
func randomDocument(r *rand.Rand, depth int, indent string) string {
	scalars := []string{"a", "b c", "'d'", `"e\tf"`, "1", "true", "null", "~", "[x, y]", "{x: 1}", "|\n" + indent + "  t\n" + indent + "   u",
		">-\n" + indent + "  v\n\n" + indent + "  w", "&a z", "*a", "!!str 2", "'multi\n" + indent + "  line'", "p\n" + indent + "  q", ""}
	if depth > 3 || r.Intn(3) == 0 {
		return " " + scalars[r.Intn(len(scalars))]
	}
	var sb strings.Builder
	seq := r.Intn(2) == 0
	for i, n := 0, r.Intn(3)+1; i < n; i++ {
		sb.WriteString("\n" + indent)
		if seq {
			sb.WriteString("-")
		} else {
			sb.WriteString([]string{"name", "version", "files", "src", "k", "? x\n" + indent}[r.Intn(6)] + ":")
		}
		sb.WriteString(randomDocument(r, depth+1, indent+"  "))
		if r.Intn(8) == 0 {
			sb.WriteString(" # c")
		}
	}
	return sb.String()
}

func mutate(r *rand.Rand, s string) string {
	for n := r.Intn(3); n > 0 && s != ""; n-- {
		i := r.Intn(len(s))
		for i > 0 && s[i]&0xC0 == 0x80 {
			i--
		}
		if r.Intn(2) == 0 {
			s = s[:i] + pieces[r.Intn(len(pieces))] + s[i:]
		} else if s[i] < 0x80 {
			s = s[:i] + s[i+1:]
		}
	}
	return s
}

func TestYAMLRandomParity(t *testing.T) {
	s := setup(t)
	seed, n := envInt("PARITY_SEED", 1), envInt("PARITY_N", 4000)
	r := rand.New(rand.NewSource(int64(seed)))
	var b batch
	for i := 0; i < n; i++ {
		switch i % 4 {
		case 0:
			b.validate(randomFragment(r, 25))
		case 1:
			b.validate(manifestWith(randomFragment(r, 8), randomFragment(r, 5)))
		case 2:
			b.validate(mutate(r, strings.TrimPrefix(randomDocument(r, 0, ""), "\n")))
		case 3:
			b.validate(mutate(r, manifestWith("'"+randomFragment(r, 6)+"'", "\""+randomFragment(r, 6)+"\"")))
		}
	}
	compare(t, s, b.input.Bytes(), b.describe)
}

var textPieces = []string{
	"a", "B", "é", "😀", " ", " ", "\n", "\n", "\r", "\t", ":", "-", "?", "#", "&", "*", "!", "|", ">", "'", "\"", "%", "@", "`",
	",", "[", "]", "{", "}", "\\", "/", ".", "...", "---", "~", "null", "true", "False", "1", "0x1", "0o7", "+", "e5", ".inf", "<<",
	"\x00", "\x07", "\x0b", "\x1b", "\x7f", "\u0085", "\u00a0", "\u2028", "\u2029", "\ufeff", "=", "yes", "long words here ",
}

func randomText(r *rand.Rand) string {
	var sb strings.Builder
	n := r.Intn(8)
	if r.Intn(20) == 0 {
		n = r.Intn(60)
	}
	for ; n > 0; n-- {
		sb.WriteString(textPieces[r.Intn(len(textPieces))])
	}
	return sb.String()
}

func randomQuoted(r *rand.Rand) string {
	q := jsval.Quote(randomText(r))
	if r.Intn(25) == 0 { // a lone surrogate
		return q[:len(q)-1] + `\udc00"`
	}
	if r.Intn(60) == 0 { // longer than the key limit
		return `"` + strings.Repeat("k", 1020+r.Intn(12)) + q[1:]
	}
	return q
}

func randomValue(r *rand.Rand, depth int) string {
	switch k := r.Intn(8); {
	case k == 0:
		return []string{"null", "true", "false", "0", "-0", "12", "-3.5", "1e400", "1e-7"}[r.Intn(9)]
	case k == 1 && depth < 3:
		var items []string
		for n := r.Intn(3); n > 0; n-- {
			items = append(items, randomValue(r, depth+1))
		}
		return "[" + strings.Join(items, ",") + "]"
	case k == 2 && depth < 3:
		var items []string
		for n := r.Intn(3); n > 0; n-- {
			items = append(items, randomQuoted(r)+":"+randomValue(r, depth+1))
		}
		return "{" + strings.Join(items, ",") + "}"
	}
	return randomQuoted(r)
}

func TestWriteRandomParity(t *testing.T) {
	s := setup(t)
	seed, n := envInt("PARITY_SEED", 1), envInt("PARITY_N", 4000)
	r := rand.New(rand.NewSource(int64(seed)))
	text := func() string {
		q := randomQuoted(r)
		if q == `""` {
			return `"x"`
		}
		return q
	}
	var b batch
	for i := 0; i < n/2; i++ {
		args := fmt.Sprintf(`{"path":"w%d.yml","package":{"name":%s,"version":%s,"architecture":%s,"description":%s,"depends":[%s],%s:%s},"files":[{"src":%s,"dest":%s,%s:%s}],"conffiles":[%s],"postinst":%s,%s:%s}`,
			i, text(), text(), text(), text(), text(), randomQuoted(r), randomValue(r, 0), text(), text(), randomQuoted(r), randomValue(r, 0),
			text(), randomQuoted(r), randomQuoted(r), randomValue(r, 0))
		b.tool("write_metalfile", args)
		// Read it back: parsing what was written must also agree.
	}
	compare(t, s, b.input.Bytes(), b.describe)

	// The files just written, fed to validate.
	var back batch
	files, _ := filepath.Glob(filepath.Join(s.dir, "w*.yml"))
	for _, f := range files {
		content, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		back.validate(string(content))
	}
	compare(t, s, back.input.Bytes(), back.describe)
}
