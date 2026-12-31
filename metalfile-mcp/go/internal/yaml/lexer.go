// Package yaml is a port of the parts of the npm "yaml" package 2.8.2 that the
// old server used: parse() and stringify(value, {lineWidth: 0}). Names and
// control flow follow the original so the two can be compared side by side.
// Source text is handled as UTF-16 because error positions are.
package yaml

// eof stands for JavaScript's undefined when reading past the end.
const eof = rune(-1)

const (
	chBOM      = 0xFEFF
	chDocument = 0x02
	chFlowEnd  = 0x18
	chScalar   = 0x1F
)

func isEmpty(ch rune) bool {
	switch ch {
	case eof, ' ', '\n', '\r', '\t':
		return true
	}
	return false
}

func isFlowIndicator(ch rune) bool {
	switch ch {
	case ',', '[', ']', '{', '}':
		return true
	}
	return false
}

func isHex(ch rune) bool {
	return ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F'
}

func isTagChar(ch rune) bool {
	if ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' {
		return true
	}
	switch ch {
	case '-', '#', ';', '/', '?', ':', '@', '&', '=', '+', '$', '_', '.', '!', '~', '*', '\'', '(', ')':
		return true
	}
	return false
}

func isNotAnchorChar(ch rune) bool {
	switch ch {
	case eof, ' ', ',', '[', ']', '{', '}', '\n', '\r', '\t':
		return true
	}
	return false
}

func at(s []uint16, i int) rune {
	if i < 0 || i >= len(s) {
		return eof
	}
	return rune(s[i])
}

// substring is String.prototype.substring: clamps and swaps its bounds.
func substring(s []uint16, a, b int) []uint16 {
	a, b = max(0, min(a, len(s))), max(0, min(b, len(s)))
	if a > b {
		a, b = b, a
	}
	return s[a:b]
}

func indexFrom(s []uint16, c uint16, from int) int {
	for i := max(from, 0); i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

type lexer struct {
	blockScalarIndent int
	blockScalarKeep   bool
	buffer            []uint16
	flowKey           bool
	flowLevel         int
	indentNext        int
	indentValue       int
	pos               int
	lineEnd           int // cached position of the next newline
	lineEndKnown      bool
	out               [][]uint16
}

func lex(source []uint16) [][]uint16 {
	l := &lexer{blockScalarIndent: -1, buffer: source}
	next := "stream"
	for next != "" && l.pos+1 <= len(l.buffer) {
		next = l.parseNext(next)
	}
	return l.out
}

func (l *lexer) emit(s []uint16) { l.out = append(l.out, s) }

func (l *lexer) emitMarker(c uint16) { l.emit([]uint16{c}) }

func (l *lexer) atLineEnd() bool {
	i := l.pos
	ch := at(l.buffer, i)
	for ch == ' ' || ch == '\t' {
		i++
		ch = at(l.buffer, i)
	}
	if ch == eof || ch == '#' || ch == '\n' {
		return true
	}
	if ch == '\r' {
		return at(l.buffer, i+1) == '\n'
	}
	return false
}

func (l *lexer) charAt(n int) rune { return at(l.buffer, l.pos+n) }

func (l *lexer) continueScalar(offset int) int {
	ch := at(l.buffer, offset)
	if l.indentNext > 0 {
		indent := 0
		for ch == ' ' {
			indent++
			ch = at(l.buffer, indent+offset)
		}
		if ch == '\r' {
			if at(l.buffer, indent+offset+1) == '\n' {
				return offset + indent + 1
			}
		}
		if ch == '\n' || indent >= l.indentNext {
			return offset + indent
		}
		return -1
	}
	if ch == '-' || ch == '.' {
		if l.isDocumentMarker(offset) {
			return -1
		}
	}
	return offset
}

func (l *lexer) isDocumentMarker(offset int) bool {
	c := at(l.buffer, offset)
	return (c == '-' || c == '.') && at(l.buffer, offset+1) == c && at(l.buffer, offset+2) == c && isEmpty(at(l.buffer, offset+3))
}

func (l *lexer) getLine() []uint16 {
	if !l.lineEndKnown || (l.lineEnd != -1 && l.lineEnd < l.pos) {
		l.lineEnd, l.lineEndKnown = indexFrom(l.buffer, '\n', l.pos), true
	}
	end := l.lineEnd
	if end == -1 {
		return substring(l.buffer, l.pos, len(l.buffer))
	}
	if at(l.buffer, end-1) == '\r' {
		end--
	}
	return substring(l.buffer, l.pos, end)
}

func (l *lexer) parseNext(next string) string {
	switch next {
	case "stream":
		return l.parseStream()
	case "line-start":
		return l.parseLineStart()
	case "block-start":
		return l.parseBlockStart()
	case "doc":
		return l.parseDocument()
	case "flow":
		return l.parseFlowCollection()
	case "quoted-scalar":
		return l.parseQuotedScalar()
	case "block-scalar":
		return l.parseBlockScalar()
	case "plain-scalar":
		return l.parsePlainScalar()
	}
	return ""
}

func (l *lexer) parseStream() string {
	line := l.getLine()
	if at(line, 0) == chBOM {
		l.pushCount(1)
		line = line[1:]
	}
	if at(line, 0) == '%' {
		dirEnd := len(line)
		cs := indexFrom(line, '#', 0)
		for cs != -1 {
			ch := at(line, cs-1)
			if ch == ' ' || ch == '\t' {
				dirEnd = cs - 1
				break
			}
			cs = indexFrom(line, '#', cs+1)
		}
		for {
			ch := at(line, dirEnd-1)
			if ch != ' ' && ch != '\t' {
				break
			}
			dirEnd--
		}
		n := l.pushCount(dirEnd)
		n += l.pushSpaces(true)
		l.pushCount(len(line) - n) // possible comment
		l.pushNewline()
		return "stream"
	}
	if l.atLineEnd() {
		sp := l.pushSpaces(true)
		l.pushCount(len(line) - sp)
		l.pushNewline()
		return "stream"
	}
	l.emitMarker(chDocument)
	return l.parseLineStart()
}

func (l *lexer) parseLineStart() string {
	ch := l.charAt(0)
	if (ch == '-' || ch == '.') && l.isDocumentMarker(l.pos) {
		l.pushCount(3)
		l.indentValue = 0
		l.indentNext = 0
		if ch == '-' {
			return "doc"
		}
		return "stream"
	}
	l.indentValue = l.pushSpaces(false)
	if l.indentNext > l.indentValue && !isEmpty(l.charAt(1)) {
		l.indentNext = l.indentValue
	}
	return l.parseBlockStart()
}

func (l *lexer) parseBlockStart() string {
	ch0, ch1 := l.charAt(0), l.charAt(1)
	if (ch0 == '-' || ch0 == '?' || ch0 == ':') && isEmpty(ch1) {
		n := l.pushCount(1)
		n += l.pushSpaces(true)
		l.indentNext = l.indentValue + 1
		l.indentValue += n
		return l.parseBlockStart()
	}
	return "doc"
}

func (l *lexer) parseDocument() string {
	l.pushSpaces(true)
	line := l.getLine()
	n := l.pushIndicators()
	switch at(line, n) {
	case '#':
		l.pushCount(len(line) - n)
		fallthrough
	case eof:
		l.pushNewline()
		return l.parseLineStart()
	case '{', '[':
		l.pushCount(1)
		l.flowKey = false
		l.flowLevel = 1
		return "flow"
	case '}', ']':
		l.pushCount(1)
		return "doc"
	case '*':
		l.pushUntil(isNotAnchorChar)
		return "doc"
	case '"', '\'':
		return l.parseQuotedScalar()
	case '|', '>':
		n += l.parseBlockScalarHeader()
		n += l.pushSpaces(true)
		l.pushCount(len(line) - n)
		l.pushNewline()
		return l.parseBlockScalar()
	}
	return l.parsePlainScalar()
}

func (l *lexer) parseFlowCollection() string {
	var nl, sp int
	indent := -1
	for {
		nl = l.pushNewline()
		if nl > 0 {
			sp = l.pushSpaces(false)
			indent = sp
			l.indentValue = sp
		} else {
			sp = 0
		}
		sp += l.pushSpaces(true)
		if nl+sp <= 0 {
			break
		}
	}
	line := l.getLine()
	marker := len(line) >= 3 && (line[0] == '-' && line[1] == '-' && line[2] == '-' || line[0] == '.' && line[1] == '.' && line[2] == '.')
	if (indent != -1 && indent < l.indentNext && at(line, 0) != '#') || (indent == 0 && marker && isEmpty(at(line, 3))) {
		atFlowEndMarker := indent == l.indentNext-1 && l.flowLevel == 1 && (at(line, 0) == ']' || at(line, 0) == '}')
		if !atFlowEndMarker {
			l.flowLevel = 0
			l.emitMarker(chFlowEnd)
			return l.parseLineStart()
		}
	}
	n := 0
	for at(line, n) == ',' {
		n += l.pushCount(1)
		n += l.pushSpaces(true)
		l.flowKey = false
	}
	n += l.pushIndicators()
	switch at(line, n) {
	case eof:
		return "flow"
	case '#':
		l.pushCount(len(line) - n)
		return "flow"
	case '{', '[':
		l.pushCount(1)
		l.flowKey = false
		l.flowLevel++
		return "flow"
	case '}', ']':
		l.pushCount(1)
		l.flowKey = true
		l.flowLevel--
		if l.flowLevel != 0 {
			return "flow"
		}
		return "doc"
	case '*':
		l.pushUntil(isNotAnchorChar)
		return "flow"
	case '"', '\'':
		l.flowKey = true
		return l.parseQuotedScalar()
	case ':':
		next := l.charAt(1)
		if l.flowKey || isEmpty(next) || next == ',' {
			l.flowKey = false
			l.pushCount(1)
			l.pushSpaces(true)
			return "flow"
		}
	}
	l.flowKey = false
	return l.parsePlainScalar()
}

func (l *lexer) afterScalar() string {
	if l.flowLevel != 0 {
		return "flow"
	}
	return "doc"
}

func (l *lexer) parseQuotedScalar() string {
	quote := uint16(l.charAt(0))
	end := indexFrom(l.buffer, quote, l.pos+1)
	if quote == '\'' {
		for end != -1 && at(l.buffer, end+1) == '\'' {
			end = indexFrom(l.buffer, '\'', end+2)
		}
	} else {
		for end != -1 {
			n := 0
			for at(l.buffer, end-1-n) == '\\' {
				n++
			}
			if n%2 == 0 {
				break
			}
			end = indexFrom(l.buffer, '"', end+1)
		}
	}
	qb := substring(l.buffer, 0, end)
	nl := indexFrom(qb, '\n', l.pos)
	if nl != -1 {
		for nl != -1 {
			cs := l.continueScalar(nl + 1)
			if cs == -1 {
				break
			}
			nl = indexFrom(qb, '\n', cs)
		}
		if nl != -1 {
			if at(qb, nl-1) == '\r' {
				end = nl - 2
			} else {
				end = nl - 1
			}
		}
	}
	if end == -1 {
		end = len(l.buffer)
	}
	l.pushToIndex(end+1, false)
	return l.afterScalar()
}

func (l *lexer) parseBlockScalarHeader() int {
	l.blockScalarIndent = -1
	l.blockScalarKeep = false
	i := l.pos
	for {
		i++
		ch := at(l.buffer, i)
		if ch == '+' {
			l.blockScalarKeep = true
		} else if ch > '0' && ch <= '9' {
			l.blockScalarIndent = int(ch-'0') - 1
		} else if ch != '-' {
			break
		}
	}
	return l.pushUntil(func(ch rune) bool { return isEmpty(ch) || ch == '#' })
}

func (l *lexer) parseBlockScalar() string {
	nl := l.pos - 1 // may be -1
	indent := 0
	var ch rune
loop:
	for i := l.pos; ; i++ {
		ch = at(l.buffer, i)
		if ch == eof {
			break
		}
		switch ch {
		case ' ':
			indent++
		case '\n':
			nl = i
			indent = 0
		case '\r':
			if at(l.buffer, i+1) != '\n' {
				break loop
			}
		default:
			break loop
		}
	}
	if indent >= l.indentNext {
		if l.blockScalarIndent == -1 {
			l.indentNext = indent
		} else if l.indentNext == 0 {
			l.indentNext = l.blockScalarIndent + 1
		} else {
			l.indentNext = l.blockScalarIndent + l.indentNext
		}
		for {
			cs := l.continueScalar(nl + 1)
			if cs == -1 {
				break
			}
			nl = indexFrom(l.buffer, '\n', cs)
			if nl == -1 {
				break
			}
		}
		if nl == -1 {
			nl = len(l.buffer)
		}
	}
	i := nl + 1
	ch = at(l.buffer, i)
	for ch == ' ' {
		i++
		ch = at(l.buffer, i)
	}
	if ch == '\t' {
		for ch == '\t' || ch == ' ' || ch == '\r' || ch == '\n' {
			i++
			ch = at(l.buffer, i)
		}
		nl = i - 1
	} else if !l.blockScalarKeep {
		for {
			i := nl - 1
			ch := at(l.buffer, i)
			if ch == '\r' {
				i--
				ch = at(l.buffer, i)
			}
			lastChar := i // drop the line if last char not more indented
			for ch == ' ' {
				i--
				ch = at(l.buffer, i)
			}
			if ch == '\n' && i >= l.pos && i+1+indent > lastChar {
				nl = i
			} else {
				break
			}
		}
	}
	l.emitMarker(chScalar)
	l.pushToIndex(nl+1, true)
	return l.parseLineStart()
}

func (l *lexer) parsePlainScalar() string {
	inFlow := l.flowLevel > 0
	end := l.pos - 1
	i := l.pos - 1
	for {
		i++
		ch := at(l.buffer, i)
		if ch == eof {
			break
		}
		if ch == ':' {
			next := at(l.buffer, i+1)
			if isEmpty(next) || (inFlow && isFlowIndicator(next)) {
				break
			}
			end = i
		} else if isEmpty(ch) {
			next := at(l.buffer, i+1)
			if ch == '\r' {
				if next == '\n' {
					i++
					ch = '\n'
					next = at(l.buffer, i+1)
				} else {
					end = i
				}
			}
			if next == '#' || (inFlow && isFlowIndicator(next)) {
				break
			}
			if ch == '\n' {
				cs := l.continueScalar(i + 1)
				if cs == -1 {
					break
				}
				i = max(i, cs-2) // advance, but still account for ' #'
			}
		} else {
			if inFlow && isFlowIndicator(ch) {
				break
			}
			end = i
		}
	}
	l.emitMarker(chScalar)
	l.pushToIndex(end+1, true)
	if inFlow {
		return "flow"
	}
	return "doc"
}

func (l *lexer) pushCount(n int) int {
	if n > 0 {
		l.emit(substring(l.buffer, l.pos, l.pos+n))
		l.pos += n
		return n
	}
	return 0
}

func (l *lexer) pushToIndex(i int, allowEmpty bool) int {
	// String.prototype.slice does not swap its bounds.
	a, b := min(l.pos, len(l.buffer)), max(0, min(i, len(l.buffer)))
	if a < b {
		l.emit(l.buffer[a:b])
		l.pos += b - a
		return b - a
	}
	if allowEmpty {
		l.emit(nil)
	}
	return 0
}

func (l *lexer) pushIndicators() int {
	switch l.charAt(0) {
	case '!':
		n := l.pushTag()
		n += l.pushSpaces(true)
		return n + l.pushIndicators()
	case '&':
		n := l.pushUntil(isNotAnchorChar)
		n += l.pushSpaces(true)
		return n + l.pushIndicators()
	case '-', '?', ':':
		inFlow := l.flowLevel > 0
		ch1 := l.charAt(1)
		if isEmpty(ch1) || (inFlow && isFlowIndicator(ch1)) {
			if !inFlow {
				l.indentNext = l.indentValue + 1
			} else if l.flowKey {
				l.flowKey = false
			}
			n := l.pushCount(1)
			n += l.pushSpaces(true)
			return n + l.pushIndicators()
		}
	}
	return 0
}

func (l *lexer) pushTag() int {
	if l.charAt(1) == '<' {
		i := l.pos + 2
		ch := at(l.buffer, i)
		for !isEmpty(ch) && ch != '>' {
			i++
			ch = at(l.buffer, i)
		}
		if ch == '>' {
			i++
		}
		return l.pushToIndex(i, false)
	}
	i := l.pos + 1
	ch := at(l.buffer, i)
	for ch != eof {
		if isTagChar(ch) {
			i++
		} else if ch == '%' && isHex(at(l.buffer, i+1)) && isHex(at(l.buffer, i+2)) {
			i += 3
		} else {
			break
		}
		ch = at(l.buffer, i)
	}
	return l.pushToIndex(i, false)
}

func (l *lexer) pushNewline() int {
	switch l.charAt(0) {
	case '\n':
		return l.pushCount(1)
	case '\r':
		if l.charAt(1) == '\n' {
			return l.pushCount(2)
		}
	}
	return 0
}

func (l *lexer) pushSpaces(allowTabs bool) int {
	i := l.pos
	for ch := at(l.buffer, i); ch == ' ' || (allowTabs && ch == '\t'); ch = at(l.buffer, i) {
		i++
	}
	n := i - l.pos
	if n > 0 {
		l.emit(l.buffer[l.pos:i])
		l.pos = i
	}
	return n
}

func (l *lexer) pushUntil(test func(rune) bool) int {
	i := l.pos
	for !test(at(l.buffer, i)) {
		i++
	}
	return l.pushToIndex(i, false)
}
