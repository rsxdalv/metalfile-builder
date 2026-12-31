package yaml

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"metalfile-mcp/internal/jsval"
)

// Values that JSON cannot express but tags can produce. Only their JavaScript
// type is observable, apart from identity.
type (
	// Date is a !!timestamp.
	Date struct{ _ byte }
	// Binary is a !!binary buffer.
	Binary struct{ _ byte }
	// Set is a !!set.
	Set struct{ Values []any }
	// Map is a !!omap.
	Map struct{ Keys, Values []any }
	// Symbol is a merge key used as a value.
	Symbol struct{ _ byte }
)

func composeScalar(ctx *docCtx, t *token, tagToken *token, onError errorFunc) *node {
	var n *node
	var value []uint16
	if t.typ == "block-scalar" {
		n, value = resolveBlockScalar(ctx, t, onError)
	} else {
		n, value = resolveFlowScalar(t, onError)
	}
	text := jsval.FromUTF16(value)
	tagName := ""
	if tagToken != nil {
		tagName = ctx.directives.tagName(jsval.FromUTF16(tagToken.source), func(m string) { onError(tokPos(tagToken), m) })
	}
	at := t
	if tagToken != nil {
		at = tagToken
	}
	n.value = text
	switch {
	case tagName != "":
		if err := resolveByName(ctx.version, tagName, text, n); err != "" {
			onError(tokPos(at), err)
		}
		n.tag = tagName
	case t.typ == "scalar":
		resolveByTest(ctx, text, n)
	}
	return n
}

const (
	tagPrefix = "tag:yaml.org,2002:"
	tsPattern = `^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})(?:(?:t|T|[ \t]+)([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2}(\.[0-9]+)?)(?:[ \t]*(Z|[-+][012]?[0-9](?::[0-9]{2})?))?)?$`
)

type scalarTag struct {
	tag     string
	test    *regexp.Regexp
	resolve func(string) any
}

func rx(s string) *regexp.Regexp { return regexp.MustCompile(s) }

func nullValue(string) any { return nil }

var coreTags = []scalarTag{
	{"null", rx(`^(?:~|[Nn]ull|NULL)?$`), nullValue},
	{"bool", rx(`^(?:[Tt]rue|TRUE|[Ff]alse|FALSE)$`), func(s string) any { return s[0] == 't' || s[0] == 'T' }},
	{"int", rx(`^0o[0-7]+$`), func(s string) any { return parseInt(s[2:], 8) }},
	{"int", rx(`^[-+]?[0-9]+$`), func(s string) any { return parseFloat(s) }},
	{"int", rx(`^0x[0-9a-fA-F]+$`), func(s string) any { return parseInt(s[2:], 16) }},
	{"float", rx(`^(?:[-+]?\.(?:inf|Inf|INF)|\.nan|\.NaN|\.NAN)$`), infOrNaN},
	{"float", rx(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)[eE][-+]?[0-9]+$`), func(s string) any { return parseFloat(s) }},
	{"float", rx(`^[-+]?(?:\.[0-9]+|[0-9]+\.[0-9]*)$`), func(s string) any { return parseFloat(s) }},
}

var yaml11Tags = []scalarTag{
	{"null", rx(`^(?:~|[Nn]ull|NULL)?$`), nullValue},
	{"bool", rx(`^(?:Y|y|[Yy]es|YES|[Tt]rue|TRUE|[Oo]n|ON)$`), func(string) any { return true }},
	{"bool", rx(`^(?:N|n|[Nn]o|NO|[Ff]alse|FALSE|[Oo]ff|OFF)$`), func(string) any { return false }},
	{"int", rx(`^[-+]?0b[0-1_]+$`), int11(3, 2)},
	{"int", rx(`^[-+]?0[0-7_]+$`), int11(1, 8)},
	{"int", rx(`^[-+]?[0-9][0-9_]*$`), int11(0, 10)},
	{"int", rx(`^[-+]?0x[0-9a-fA-F_]+$`), int11(2, 16)},
	{"float", rx(`^(?:[-+]?\.(?:inf|Inf|INF)|\.nan|\.NaN|\.NAN)$`), infOrNaN},
	{"float", rx(`^[-+]?(?:[0-9][0-9_]*)?(?:\.[0-9_]*)?[eE][-+]?[0-9]+$`), float11},
	{"float", rx(`^[-+]?(?:[0-9][0-9_]*)?\.[0-9_]*$`), float11},
	{"merge", rx(`^<<$`), nil},
	{"int", rx(`^[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+$`), sexagesimal},
	{"float", rx(`^[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*$`), sexagesimal},
	{"timestamp", rx(tsPattern), func(string) any { return &Date{} }},
}

func infOrNaN(s string) any {
	if strings.HasSuffix(strings.ToLower(s), "nan") {
		return math.NaN()
	}
	if s[0] == '-' {
		return math.Inf(-1)
	}
	return math.Inf(1)
}

var floatLiteral = rx(`^[-+]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][-+]?\d+)?`)

func parseFloat(s string) float64 {
	m := floatLiteral.FindString(s)
	if m == "" {
		return math.NaN()
	}
	f, _ := strconv.ParseFloat(m, 64)
	return f
}

func parseInt(s string, radix int) float64 {
	sign := 1.0
	if s != "" && (s[0] == '-' || s[0] == '+') {
		if s[0] == '-' {
			sign = -1
		}
		s = s[1:]
	}
	n, v := 0, 0.0
	for ; n < len(s); n++ {
		d, err := strconv.ParseUint(s[n:n+1], radix, 8)
		if err != nil {
			break
		}
		v = v*float64(radix) + float64(d)
	}
	if n == 0 {
		return math.NaN()
	}
	if radix == 10 {
		v, _ = strconv.ParseFloat(s[:n], 64)
	}
	return sign * v
}

// int11 is the YAML 1.1 integer resolver; offset skips the radix prefix.
func int11(offset, radix int) func(string) any {
	return func(s string) any {
		sign := 1.0
		skip := offset
		if radix == 2 {
			skip = 2
		}
		if s[0] == '-' || s[0] == '+' {
			if s[0] == '-' {
				sign = -1
			}
			skip++
		}
		return sign * parseInt(strings.ReplaceAll(s[min(skip, len(s)):], "_", ""), radix)
	}
}

func float11(s string) any { return parseFloat(strings.ReplaceAll(s, "_", "")) }

func sexagesimal(s string) any {
	sign := 1.0
	if s[0] == '-' || s[0] == '+' {
		if s[0] == '-' {
			sign = -1
		}
		s = s[1:]
	}
	v := 0.0
	for _, part := range strings.Split(strings.ReplaceAll(s, "_", ""), ":") {
		n, _ := strconv.ParseFloat(part, 64)
		v = v*60 + n
	}
	return sign * v
}

func schemaTags(version string) []scalarTag {
	if version == "1.1" {
		return yaml11Tags
	}
	return coreTags
}

func setMerge(n *node) {
	n.value = &Symbol{}
	n.merge = true
}

func resolveByTest(ctx *docCtx, text string, n *node) {
	for _, t := range schemaTags(ctx.version) {
		if t.tag == "merge" && !ctx.atKey {
			continue
		}
		if t.test.MatchString(text) {
			if t.tag == "merge" {
				setMerge(n)
			} else {
				n.value = t.resolve(text)
			}
			return
		}
	}
}

// resolveByName applies an explicit tag and returns an error message, if any.
// Tags the original only warns about leave the value as a string.
func resolveByName(version, tagName, text string, n *node) string {
	name, standard := strings.CutPrefix(tagName, tagPrefix)
	if tagName == "!" || !standard || name == "str" {
		return ""
	}
	for _, t := range schemaTags(version) {
		if t.tag == name && t.test.MatchString(text) {
			if name == "merge" {
				setMerge(n)
			} else {
				n.value = t.resolve(text)
			}
			return ""
		}
	}
	if version == "1.1" {
		if name == "binary" {
			n.value = &Binary{}
		}
		return ""
	}
	switch name {
	case "binary":
		n.value = &Binary{}
	case "merge":
		setMerge(n)
	case "timestamp":
		if !yaml11Tags[len(yaml11Tags)-1].test.MatchString(text) {
			return "!!timestamp expects a date, starting with yyyy-mm-dd"
		}
		n.value = &Date{}
	}
	return ""
}

func resolveFlowScalar(t *token, onError errorFunc) (*node, []uint16) {
	offset, source := t.offset, t.source
	rel := func(r int, msg string) { onError(numPos(offset+r), msg) }
	var value []uint16
	n := &node{kind: kScalar}
	switch t.typ {
	case "scalar":
		n.plain = true
		value = plainValue(source, rel)
	case "single-quoted-scalar":
		value = singleQuotedValue(source, rel)
	case "double-quoted-scalar":
		value = doubleQuotedValue(source, rel)
	default:
		onError(tokPos(t), "Expected a flow scalar value, but found: "+t.typ)
		n.rng = [3]int{offset, offset + len(source), offset + len(source)}
		return n, nil
	}
	valueEnd := offset + len(source)
	comment, end := resolveEnd(tokens(t.end), valueEnd, true, onError)
	n.commented = comment
	n.rng = [3]int{offset, valueEnd, end}
	return n, value
}

func plainValue(source []uint16, onError func(int, string)) []uint16 {
	bad := ""
	switch at(source, 0) {
	case '\t':
		bad = "a tab character"
	case ',':
		bad = "flow indicator character ,"
	case '%':
		bad = "directive indicator character %"
	case '|', '>':
		bad = "block scalar indicator " + string(rune(source[0]))
	case '@', '`':
		bad = "reserved character " + string(rune(source[0]))
	}
	if bad != "" {
		onError(0, "Plain value cannot start with "+bad)
	}
	return foldLines(source)
}

func singleQuotedValue(source []uint16, onError func(int, string)) []uint16 {
	if at(source, len(source)-1) != '\'' || len(source) == 1 {
		onError(len(source), "Missing closing 'quote")
	}
	var inner []uint16
	if len(source) > 2 {
		inner = source[1 : len(source)-1]
	}
	folded := foldLines(inner)
	out := make([]uint16, 0, len(folded))
	for i := 0; i < len(folded); i++ {
		out = append(out, folded[i])
		if folded[i] == '\'' && at(folded, i+1) == '\'' {
			i++
		}
	}
	return out
}

func isBlank(c rune) bool { return c == ' ' || c == '\t' }

// foldedLine matches one "text, trailing space, newline" at pos and returns the
// text without that space and the position after the newline.
func foldedLine(source []uint16, pos int) (text []uint16, next int, ok bool) {
	j := indexFrom(source, '\n', pos)
	if j < 0 {
		return nil, pos, false
	}
	e := j
	if e > pos && source[e-1] == '\r' {
		e--
	}
	for e > pos && isBlank(rune(source[e-1])) {
		e--
	}
	return source[pos:e], j + 1, true
}

func skipBlanks(source []uint16, pos int) int {
	for isBlank(at(source, pos)) {
		pos++
	}
	return pos
}

func foldLines(source []uint16) []uint16 {
	first, pos, ok := foldedLine(source, 0)
	if !ok {
		return source
	}
	res := append([]uint16(nil), first...)
	sep := uint16(' ')
	for {
		text, next, ok := foldedLine(source, skipBlanks(source, pos))
		if !ok {
			break
		}
		if len(text) == 0 {
			if sep == '\n' {
				res = append(res, sep)
			} else {
				sep = '\n'
			}
		} else {
			res = append(append(res, sep), text...)
			sep = ' '
		}
		pos = next
	}
	res = append(res, sep)
	return append(res, source[min(skipBlanks(source, pos), len(source)):]...)
}

var escapeCodes = map[rune]uint16{
	'0': 0, 'a': 7, 'b': 8, 'e': 0x1b, 'f': 12, 'n': 10, 'r': 13, 't': 9, 'v': 11,
	'N': 0x85, '_': 0xa0, 'L': 0x2028, 'P': 0x2029, ' ': ' ', '"': '"', '/': '/', '\\': '\\', '\t': '\t',
}

func doubleQuotedValue(source []uint16, onError func(int, string)) []uint16 {
	var res []uint16
	for i := 1; i < len(source)-1; i++ {
		ch := rune(source[i])
		switch {
		case ch == '\r' && at(source, i+1) == '\n':
		case ch == '\n':
			fold := 0
			c := at(source, i+1)
			for c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				if c == '\r' && at(source, i+2) != '\n' {
					break
				}
				if c == '\n' {
					fold++
				}
				i++
				c = at(source, i+1)
			}
			if fold == 0 {
				res = append(res, ' ')
			}
			for ; fold > 0; fold-- {
				res = append(res, '\n')
			}
		case ch == '\\':
			i++
			next := at(source, i)
			if cc, ok := escapeCodes[next]; ok {
				res = append(res, cc)
			} else if next == '\n' || (next == '\r' && at(source, i+1) == '\n') {
				if next == '\r' {
					i++
				}
				for c := at(source, i+1); c == ' ' || c == '\t'; c = at(source, i+1) {
					i++
				}
			} else if next == 'x' || next == 'u' || next == 'U' {
				length := 2
				if next == 'u' {
					length = 4
				} else if next == 'U' {
					length = 8
				}
				res = append(res, parseCharCode(source, i+1, length, onError)...)
				i += length
			} else {
				raw := substring(source, i-1, i+1)
				onError(i-1, "Invalid escape sequence "+jsval.FromUTF16(raw))
				res = append(res, raw...)
			}
		case ch == ' ' || ch == '\t':
			wsStart := i
			next := at(source, i+1)
			for next == ' ' || next == '\t' {
				i++
				next = at(source, i+1)
			}
			if next != '\n' && !(next == '\r' && at(source, i+2) == '\n') {
				res = append(res, substring(source, wsStart, i+1)...)
			}
		default:
			res = append(res, source[i])
		}
	}
	if at(source, len(source)-1) != '"' || len(source) == 1 {
		onError(len(source), `Missing closing "quote`)
	}
	return res
}

func parseCharCode(source []uint16, offset, length int, onError func(int, string)) []uint16 {
	cc := substring(source, offset, offset+length)
	ok := len(cc) == length
	code := uint64(0)
	for _, c := range cc {
		if !isHex(rune(c)) {
			ok = false
		}
	}
	if ok {
		code, _ = strconv.ParseUint(jsval.FromUTF16(cc), 16, 64)
	}
	if !ok {
		raw := substring(source, offset-2, offset+length)
		onError(offset-2, "Invalid escape sequence "+jsval.FromUTF16(raw))
		return raw
	}
	if code > 0x10FFFF {
		throw("Invalid code point " + strconv.FormatUint(code, 10))
	}
	if code >= 0x10000 {
		c := code - 0x10000
		return []uint16{uint16(0xD800 + c>>10), uint16(0xDC00 + c&0x3FF)}
	}
	return []uint16{uint16(code)}
}

type blockHeader struct {
	folded  bool
	indent  int
	chomp   byte
	length  int
	comment bool
}

func parseBlockScalarHeader(scalar *token, onError errorFunc) (blockHeader, bool) {
	var h blockHeader
	ps := scalar.props.a
	if ps[0].typ != "block-scalar-header" {
		onError(tokPos(ps[0]), "Block scalar header not found")
		return h, false
	}
	source := ps[0].source
	h.folded = source[0] == '>'
	errAt := -1
	for i := 1; i < len(source); i++ {
		ch := source[i]
		if h.chomp == 0 && (ch == '-' || ch == '+') {
			h.chomp = byte(ch)
		} else if h.indent == 0 && ch >= '1' && ch <= '9' {
			h.indent = int(ch - '0')
		} else if errAt == -1 {
			errAt = scalar.offset + i
		}
	}
	if errAt != -1 {
		onError(numPos(errAt), "Block scalar header includes extra characters: "+jsval.FromUTF16(source))
	}
	hasSpace := false
	h.length = len(source)
	for _, t := range ps[1:] {
		switch t.typ {
		case "space":
			hasSpace = true
			h.length += len(t.source)
		case "newline":
			h.length += len(t.source)
		case "comment":
			if !hasSpace {
				onError(tokPos(t), "Comments must be separated from other tokens by white space characters")
			}
			h.length += len(t.source)
			h.comment = len(t.source) > 1
		case "error":
			onError(tokPos(t), t.message)
			h.length += len(t.source)
		default:
			onError(tokPos(t), "Unexpected token in block scalar header: "+t.typ)
			h.length += len(t.source)
		}
	}
	return h, true
}

type blockLine struct{ indent, content []uint16 }

// splitLines is source.split(/\n( *)/) with the first line's indent separated.
func splitLines(source []uint16) []blockLine {
	var lines []blockLine
	start := 0
	for {
		i := start
		for i < len(source) && source[i] == ' ' {
			i++
		}
		j := indexFrom(source, '\n', i)
		if j < 0 {
			return append(lines, blockLine{source[start:i], source[i:]})
		}
		lines = append(lines, blockLine{source[start:i], source[i:j]})
		start = j + 1
	}
}

func resolveBlockScalar(ctx *docCtx, scalar *token, onError errorFunc) (*node, []uint16) {
	start := scalar.offset
	n := &node{kind: kScalar}
	header, ok := parseBlockScalarHeader(scalar, onError)
	if !ok {
		n.rng = [3]int{start, start, start}
		return n, nil
	}
	n.commented = header.comment
	var lines []blockLine
	if len(scalar.source) > 0 {
		lines = splitLines(scalar.source)
	}
	isBlankLine := func(c []uint16) bool { return len(c) == 0 || (len(c) == 1 && c[0] == '\r') }
	chompStart := len(lines)
	for i := len(lines) - 1; i >= 0 && isBlankLine(lines[i].content); i-- {
		chompStart = i
	}
	newlines := func(k int) []uint16 {
		out := make([]uint16, k)
		for i := range out {
			out[i] = '\n'
		}
		return out
	}
	if chompStart == 0 {
		var value []uint16
		if header.chomp == '+' && len(lines) > 0 {
			value = newlines(max(1, len(lines)-1))
		}
		end := start + header.length + len(scalar.source)
		n.rng = [3]int{start, end, end}
		return n, value
	}
	trimIndent := scalar.indent + header.indent
	offset := scalar.offset + header.length
	contentStart := 0
	for i := 0; i < chompStart; i++ {
		indent, content := lines[i].indent, lines[i].content
		if isBlankLine(content) {
			if header.indent == 0 && len(indent) > trimIndent {
				trimIndent = len(indent)
			}
		} else {
			if len(indent) < trimIndent {
				onError(numPos(offset+len(indent)), "Block scalars with more-indented leading empty lines must use an explicit indentation indicator")
			}
			if header.indent == 0 {
				trimIndent = len(indent)
			}
			contentStart = i
			if trimIndent == 0 && !ctx.atRoot {
				onError(numPos(offset), "Block scalar values in collections must be indented")
			}
			break
		}
		offset += len(indent) + len(content) + 1
	}
	for i := len(lines) - 1; i >= chompStart; i-- {
		if len(lines[i].indent) > trimIndent {
			chompStart = i + 1
		}
	}
	cut := func(s []uint16) []uint16 {
		a := trimIndent
		if a < 0 { // slice(-n) keeps the last n
			a = max(0, len(s)+a)
		}
		return s[min(a, len(s)):]
	}
	var value, sep []uint16
	prevMoreIndented := false
	for i := 0; i < contentStart; i++ {
		value = append(append(value, cut(lines[i].indent)...), '\n')
	}
	for i := contentStart; i < chompStart; i++ {
		indent, content := lines[i].indent, lines[i].content
		offset += len(indent) + len(content) + 1
		crlf := len(content) > 0 && content[len(content)-1] == '\r'
		if crlf {
			content = content[:len(content)-1]
		}
		if len(content) > 0 && len(indent) < trimIndent {
			src := "first line"
			if header.indent != 0 {
				src = "explicit indentation indicator"
			}
			back := 1
			if crlf {
				back = 2
			}
			onError(numPos(offset-len(content)-back), "Block scalar lines must not be less indented than their "+src)
			indent = nil
		}
		isSep := func(c uint16) bool { return len(sep) == 1 && sep[0] == c }
		switch {
		case !header.folded:
			value = append(append(append(value, sep...), cut(indent)...), content...)
			sep = []uint16{'\n'}
		case len(indent) > trimIndent || at(content, 0) == '\t':
			if isSep(' ') {
				sep = []uint16{'\n'}
			} else if !prevMoreIndented && isSep('\n') {
				sep = []uint16{'\n', '\n'}
			}
			value = append(append(append(value, sep...), cut(indent)...), content...)
			sep = []uint16{'\n'}
			prevMoreIndented = true
		case len(content) == 0:
			if isSep('\n') {
				value = append(value, '\n')
			} else {
				sep = []uint16{'\n'}
			}
		default:
			value = append(append(value, sep...), content...)
			sep = []uint16{' '}
			prevMoreIndented = false
		}
	}
	switch header.chomp {
	case '-':
	case '+':
		for i := chompStart; i < len(lines); i++ {
			value = append(append(value, '\n'), cut(lines[i].indent)...)
		}
		if at(value, len(value)-1) != '\n' {
			value = append(value, '\n')
		}
	default:
		value = append(value, '\n')
	}
	end := start + header.length + len(scalar.source)
	n.rng = [3]int{start, end, end}
	return n, value
}
