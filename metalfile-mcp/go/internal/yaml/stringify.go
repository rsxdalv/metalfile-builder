package yaml

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"metalfile-mcp/internal/jsval"
)

// Stringify is YAML.stringify(value, {lineWidth: 0}) for a value that came from
// JSON. With no line width there is no folding and block strings are literal.
// The top-level value must be an object.
func Stringify(value *jsval.Object) string {
	return stringifyNode(value, stringCtx{}) + "\n"
}

type stringCtx struct {
	indent      string
	implicitKey bool
}

const indentStep = "  "

func stringifyNode(v any, ctx stringCtx) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		switch {
		case math.IsNaN(x):
			return ".nan"
		case math.IsInf(x, -1):
			return "-.inf"
		case math.IsInf(x, 1):
			return ".inf"
		case x == 0 && math.Signbit(x):
			return "-0"
		}
		return jsval.FormatNumber(x)
	case string:
		return stringifyString(x, ctx)
	case []any:
		if len(x) == 0 {
			return "[]"
		}
		lines := make([]string, len(x))
		for i, it := range x {
			lines[i] = "- " + stringifyNode(it, stringCtx{indent: ctx.indent + indentStep})
		}
		return strings.Join(lines, "\n"+ctx.indent)
	case *jsval.Object:
		if x.Len() == 0 {
			return "{}"
		}
		lines := make([]string, 0, x.Len())
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			lines = append(lines, stringifyPair(k, val, ctx.indent))
		}
		return strings.Join(lines, "\n"+ctx.indent)
	}
	panic("yaml: unsupported value")
}

func stringifyPair(key string, value any, indent string) string {
	ctx := stringCtx{indent: indent + indentStep, implicitKey: true}
	str := stringifyString(key, ctx)
	explicitKey := jsval.Len16(str) > 1024
	if explicitKey {
		str = "? " + str + "\n" + indent + ":"
	} else {
		str += ":"
	}
	ctx.implicitKey = false
	valueStr := stringifyNode(value, ctx)
	ws := " "
	length := -1
	switch x := value.(type) {
	case []any:
		length = len(x)
	case *jsval.Object:
		length = x.Len()
	}
	if !explicitKey && length >= 0 {
		if strings.Contains(valueStr, "\n") || length > 0 {
			ws = "\n" + ctx.indent
		}
	} else if valueStr == "" || valueStr[0] == '\n' {
		ws = ""
	}
	return str + ws + valueStr
}

var (
	needsDoubleQuotes = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f-\x{9f}]`)
	notPlain          = regexp.MustCompile("^[\n\t ,\\[\\]{}#&*!|>'\"%@`]|^[?-]$|^[?-][ \t]|[\n:][ \t]|[ \t]\n|[\n\t ]#|[\n\t :]$")
	spaceAroundBreak  = regexp.MustCompile(`[ \t]\n|\n[ \t]`)
	trailingBlankLine = regexp.MustCompile(`\n[\t ]+$`)
	breaks            = regexp.MustCompile(`\n+`)
)

func hasLoneSurrogate(s string) bool { return jsval.WellFormed(s) != s }

// containsDocumentMarker is /^(%|---|\.\.\.)/m, with JavaScript's line breaks.
func containsDocumentMarker(s string) bool {
	for {
		if strings.HasPrefix(s, "%") || strings.HasPrefix(s, "---") || strings.HasPrefix(s, "...") {
			return true
		}
		i := strings.IndexAny(s, "\n\r\u2028\u2029")
		if i < 0 {
			return false
		}
		if s[i] < 0x80 {
			s = s[i+1:]
		} else {
			s = s[i+3:]
		}
	}
}

func stringifyString(value string, ctx stringCtx) string {
	if needsDoubleQuotes.MatchString(value) || hasLoneSurrogate(value) {
		return doubleQuotedString(value, ctx)
	}
	return plainString(value, ctx)
}

// isNotString reports whether a plain scalar would be read back as another type.
func isNotString(s string) bool {
	for _, t := range coreTags {
		if t.test.MatchString(s) {
			return true
		}
	}
	return false
}

func plainString(value string, ctx stringCtx) string {
	multiline := strings.Contains(value, "\n")
	if ctx.implicitKey && multiline {
		return quotedString(value, ctx)
	}
	if notPlain.MatchString(value) {
		if ctx.implicitKey || !multiline {
			return quotedString(value, ctx)
		}
		return blockString(value, ctx)
	}
	if !ctx.implicitKey && multiline {
		return blockString(value, ctx)
	}
	if containsDocumentMarker(value) && ctx.implicitKey && ctx.indent == indentStep {
		return quotedString(value, ctx)
	}
	if isNotString(value) {
		return quotedString(value, ctx)
	}
	return value
}

func quotedString(value string, ctx stringCtx) string {
	if strings.Contains(value, `"`) && !strings.Contains(value, "'") {
		return singleQuotedString(value, ctx)
	}
	return doubleQuotedString(value, ctx)
}

func singleQuotedString(value string, ctx stringCtx) string {
	if (ctx.implicitKey && strings.Contains(value, "\n")) || spaceAroundBreak.MatchString(value) {
		return doubleQuotedString(value, ctx)
	}
	return "'" + breaks.ReplaceAllString(strings.ReplaceAll(value, "'", "''"), "${0}\n"+ctx.indent) + "'"
}

var shortEscapes = map[string]string{
	"0000": `\0`, "0007": `\a`, "000b": `\v`, "001b": `\e`, "0085": `\N`, "00a0": `\_`, "2028": `\L`, "2029": `\P`,
}

func doubleQuotedString(value string, ctx stringCtx) string {
	json := jsval.Quote(value)
	const minMultiLineLength = 40
	length := jsval.Len16(json)
	indent := ctx.indent
	byteAt := func(i int) byte {
		if i < len(json) {
			return json[i]
		}
		return 0
	}
	var str strings.Builder
	start := 0
	for i := 0; i < len(json); i++ {
		ch := json[i]
		if ch == ' ' && byteAt(i+1) == '\\' && byteAt(i+2) == 'n' {
			str.WriteString(json[start:i] + `\ `)
			i++
			start = i
			ch = '\\'
		}
		if ch != '\\' {
			continue
		}
		switch byteAt(i + 1) {
		case 'u':
			str.WriteString(json[start:i])
			code := json[i+2 : i+6]
			if short, ok := shortEscapes[code]; ok {
				str.WriteString(short)
			} else if code[:2] == "00" {
				str.WriteString(`\x` + code[2:])
			} else {
				str.WriteString(json[i : i+6])
			}
			i += 5
			start = i + 1
		case 'n':
			if ctx.implicitKey || byteAt(i+2) == '"' || length < minMultiLineLength {
				i++
			} else {
				str.WriteString(json[start:i] + "\n\n")
				for byteAt(i+2) == '\\' && byteAt(i+3) == 'n' && byteAt(i+4) != '"' {
					str.WriteByte('\n')
					i += 2
				}
				str.WriteString(indent)
				if byteAt(i+2) == ' ' {
					str.WriteByte('\\')
				}
				i++
				start = i + 1
			}
		default:
			i++
		}
	}
	if start == 0 {
		return json
	}
	return str.String() + json[start:]
}

// indentAfterBreaks adds indent after each run of newlines that is followed by
// other text.
func indentAfterBreaks(s, indent string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		sb.WriteByte(s[i])
		if s[i] == '\n' && i+1 < len(s) && s[i+1] != '\n' {
			sb.WriteString(indent)
		}
	}
	return sb.String()
}

func blockString(value string, ctx stringCtx) string {
	if trailingBlankLine.MatchString(value) {
		return quotedString(value, ctx)
	}
	indent := ctx.indent
	endStart := len(strings.TrimRight(value, "\n\t "))
	end := value[endStart:]
	chomp := ""
	if nl := strings.IndexByte(end, '\n'); nl == -1 {
		chomp = "-"
	} else if value == end || nl != len(end)-1 {
		chomp = "+"
	}
	if end != "" {
		value = value[:endStart]
		end = strings.TrimSuffix(end, "\n")
		end = indentAfterBreaks(end, indent)
	}
	startWithSpace := false
	startNl := -1
	for i := 0; i < len(value); i++ {
		if value[i] == ' ' {
			startWithSpace = true
		} else if value[i] == '\n' {
			startNl = i
		} else {
			break
		}
	}
	start := value[:startNl+1]
	if start != "" {
		value = value[len(start):]
		start = breaks.ReplaceAllString(start, "${0}"+indent)
	}
	header := chomp
	if startWithSpace {
		header = "2" + chomp
	}
	value = breaks.ReplaceAllString(value, "${0}"+indent)
	return "|" + header + "\n" + indent + start + value + end
}
