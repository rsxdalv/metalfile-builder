package yaml

import "metalfile-mcp/internal/jsval"

// token is a node of the concrete syntax tree. Lists are pointers because the
// original shares and splices JavaScript arrays; nil means the property is absent.
type token struct {
	typ       string
	offset    int
	indent    int
	hasIndent bool
	source    []uint16
	hasSource bool
	message   string

	start     *tokList // document
	flowStart *token   // flow-collection
	end       *tokList
	props     *tokList // block-scalar
	value     *token   // document
	items     []*item  // collections
}

type tokList struct{ a []*token }

func list(t ...*token) *tokList { return &tokList{a: t} }

func (l *tokList) push(t ...*token) { l.a = append(l.a, t...) }

// spliceFrom removes and returns the elements from index i on.
func (l *tokList) spliceFrom(i int) *tokList {
	i = max(0, min(i, len(l.a)))
	tail := list(append([]*token(nil), l.a[i:]...)...)
	l.a = l.a[:i]
	return tail
}

func (l *tokList) includes(typ string) bool {
	if l == nil {
		return false
	}
	for _, t := range l.a {
		if t.typ == typ {
			return true
		}
	}
	return false
}

type item struct {
	start       *tokList
	key         *token
	sep         *tokList
	value       *token
	explicitKey bool
}

func tokenType(s []uint16) string {
	switch {
	case len(s) == 0:
		return "newline"
	case len(s) == 1:
		switch s[0] {
		case chBOM:
			return "byte-order-mark"
		case chDocument:
			return "doc-mode"
		case chFlowEnd:
			return "flow-error-end"
		case chScalar:
			return "scalar"
		case '\n':
			return "newline"
		case '-':
			return "seq-item-ind"
		case '?':
			return "explicit-key-ind"
		case ':':
			return "map-value-ind"
		case '{':
			return "flow-map-start"
		case '}':
			return "flow-map-end"
		case '[':
			return "flow-seq-start"
		case ']':
			return "flow-seq-end"
		case ',':
			return "comma"
		}
	case len(s) == 2 && s[0] == '\r' && s[1] == '\n':
		return "newline"
	case len(s) == 3 && s[0] == '-' && s[1] == '-' && s[2] == '-':
		return "doc-start"
	case len(s) == 3 && s[0] == '.' && s[1] == '.' && s[2] == '.':
		return "doc-end"
	}
	switch s[0] {
	case ' ', '\t':
		return "space"
	case '#':
		return "comment"
	case '%':
		return "directive-line"
	case '*':
		return "alias"
	case '&':
		return "anchor"
	case '!':
		return "tag"
	case '\'':
		return "single-quoted-scalar"
	case '"':
		return "double-quoted-scalar"
	case '|', '>':
		return "block-scalar-header"
	}
	return ""
}

func isFlowToken(t *token) bool {
	if t == nil {
		return false
	}
	switch t.typ {
	case "alias", "scalar", "single-quoted-scalar", "double-quoted-scalar", "flow-collection":
		return true
	}
	return false
}

func findNonEmptyIndex(l *tokList) int {
	for i, t := range l.a {
		switch t.typ {
		case "space", "comment", "newline":
		default:
			return i
		}
	}
	return -1
}

func getPrevProps(parent *token) *tokList {
	switch parent.typ {
	case "document":
		return parent.start
	case "block-map":
		it := parent.items[len(parent.items)-1]
		if it.sep != nil {
			return it.sep
		}
		return it.start
	case "block-seq":
		return parent.items[len(parent.items)-1].start
	}
	return list()
}

func getFirstKeyStartProps(prev *tokList) *tokList {
	if len(prev.a) == 0 {
		return list()
	}
	i := len(prev.a) - 1
loop:
	for ; i >= 0; i-- {
		switch prev.a[i].typ {
		case "doc-start", "explicit-key-ind", "map-value-ind", "seq-item-ind", "newline":
			break loop
		}
	}
	i++
	for i < len(prev.a) && prev.a[i].typ == "space" {
		i++
	}
	return prev.spliceFrom(i)
}

func fixFlowSeqItems(fc *token) {
	if fc.flowStart.typ != "flow-seq-start" {
		return
	}
	for _, it := range fc.items {
		if it.sep != nil && it.value == nil && !it.start.includes("explicit-key-ind") && !it.sep.includes("map-value-ind") {
			if it.key != nil {
				it.value = it.key
			}
			it.key = nil
			if isFlowToken(it.value) {
				if it.value.end != nil {
					it.value.end.push(it.sep.a...)
				} else {
					it.value.end = it.sep
				}
			} else {
				it.start.push(it.sep.a...)
			}
			it.sep = nil
		}
	}
}

type parser struct {
	atNewLine  bool
	atScalar   bool
	indent     int
	offset     int
	onKeyLine  bool
	stack      []*token
	source     []uint16
	typ        string
	lineStarts []int
	out        []*token
}

func parseTokens(source []uint16) ([]*token, []int) {
	p := &parser{atNewLine: true, lineStarts: []int{0}}
	for _, lexeme := range lex(source) {
		p.next(lexeme)
	}
	for len(p.stack) > 0 {
		p.pop(nil)
	}
	return p.out, p.lineStarts
}

func (p *parser) emit(t *token) { p.out = append(p.out, t) }

func (p *parser) next(source []uint16) {
	p.source = source
	if p.atScalar {
		p.atScalar = false
		p.step()
		p.offset += len(source)
		return
	}
	switch typ := tokenType(source); typ {
	case "":
		p.pop(&token{typ: "error", offset: p.offset, message: "Not a YAML token: " + jsval.FromUTF16(source), source: source, hasSource: true})
		p.offset += len(source)
	case "scalar":
		p.atNewLine = false
		p.atScalar = true
		p.typ = "scalar"
	default:
		p.typ = typ
		p.step()
		switch typ {
		case "newline":
			p.atNewLine = true
			p.indent = 0
			p.lineStarts = append(p.lineStarts, p.offset+len(source))
		case "space":
			if p.atNewLine && at(source, 0) == ' ' {
				p.indent += len(source)
			}
		case "explicit-key-ind", "map-value-ind", "seq-item-ind":
			if p.atNewLine {
				p.indent += len(source)
			}
		case "doc-mode", "flow-error-end":
			return
		default:
			p.atNewLine = false
		}
		p.offset += len(source)
	}
}

func (p *parser) sourceToken() *token {
	return &token{typ: p.typ, offset: p.offset, indent: p.indent, hasIndent: true, source: p.source, hasSource: true}
}

func (p *parser) peek(n int) *token {
	if i := len(p.stack) - n; i >= 0 {
		return p.stack[i]
	}
	return nil
}

func (p *parser) push(t *token) { p.stack = append(p.stack, t) }

func (p *parser) step() {
	top := p.peek(1)
	if p.typ == "doc-end" && (top == nil || top.typ != "doc-end") {
		for len(p.stack) > 0 {
			p.pop(nil)
		}
		p.push(&token{typ: "doc-end", offset: p.offset, source: p.source, hasSource: true})
		return
	}
	if top == nil {
		p.stream()
		return
	}
	switch top.typ {
	case "document":
		p.document(top)
	case "alias", "scalar", "single-quoted-scalar", "double-quoted-scalar":
		p.scalar(top)
	case "block-scalar":
		p.blockScalar(top)
	case "block-map":
		p.blockMap(top)
	case "block-seq":
		p.blockSequence(top)
	case "flow-collection":
		p.flowCollection(top)
	case "doc-end":
		p.documentEnd(top)
	default:
		p.pop(nil)
	}
}

// pop finishes the top token, or attaches an error token when one is given.
func (p *parser) pop(tok *token) {
	if tok == nil {
		if len(p.stack) == 0 {
			p.emit(&token{typ: "error", offset: p.offset, hasSource: true, message: "Tried to pop an empty stack"})
			return
		}
		tok = p.stack[len(p.stack)-1]
		p.stack = p.stack[:len(p.stack)-1]
	}
	if len(p.stack) == 0 {
		p.emit(tok)
		return
	}
	top := p.peek(1)
	if tok.typ == "block-scalar" {
		tok.indent, tok.hasIndent = 0, true
		if top.hasIndent {
			tok.indent = top.indent
		}
	} else if tok.typ == "flow-collection" && top.typ == "document" {
		tok.indent = 0
	}
	if tok.typ == "flow-collection" {
		fixFlowSeqItems(tok)
	}
	switch top.typ {
	case "document":
		top.value = tok
	case "block-scalar":
		top.props.push(tok) // error
	case "block-map":
		it := top.items[len(top.items)-1]
		if it.value != nil {
			top.items = append(top.items, &item{start: list(), key: tok, sep: list()})
			p.onKeyLine = true
			return
		} else if it.sep != nil {
			it.value = tok
		} else {
			it.key, it.sep = tok, list()
			p.onKeyLine = !it.explicitKey
			return
		}
	case "block-seq":
		it := top.items[len(top.items)-1]
		if it.value != nil {
			top.items = append(top.items, &item{start: list(), value: tok})
		} else {
			it.value = tok
		}
	case "flow-collection":
		var it *item
		if len(top.items) > 0 {
			it = top.items[len(top.items)-1]
		}
		if it == nil || it.value != nil {
			top.items = append(top.items, &item{start: list(), key: tok, sep: list()})
		} else if it.sep != nil {
			it.value = tok
		} else {
			it.key, it.sep = tok, list()
		}
		return
	default:
		p.pop(nil)
		p.pop(tok)
	}
	if (top.typ == "document" || top.typ == "block-map" || top.typ == "block-seq") &&
		(tok.typ == "block-map" || tok.typ == "block-seq") && len(tok.items) > 0 {
		last := tok.items[len(tok.items)-1]
		if last.sep == nil && last.value == nil && len(last.start.a) > 0 && findNonEmptyIndex(last.start) == -1 {
			ok := tok.indent == 0
			if !ok {
				ok = true
				for _, st := range last.start.a {
					if st.typ == "comment" && st.indent >= tok.indent {
						ok = false
					}
				}
			}
			if ok {
				if top.typ == "document" {
					top.end = last.start
				} else {
					top.items = append(top.items, &item{start: last.start})
				}
				tok.items = tok.items[:len(tok.items)-1]
			}
		}
	}
}

func (p *parser) errorToken(message string) *token {
	return &token{typ: "error", offset: p.offset, message: message, source: p.source, hasSource: true}
}

func (p *parser) stream() {
	switch p.typ {
	case "directive-line":
		p.emit(&token{typ: "directive", offset: p.offset, source: p.source, hasSource: true})
	case "byte-order-mark", "space", "comment", "newline":
		p.emit(p.sourceToken())
	case "doc-mode", "doc-start":
		doc := &token{typ: "document", offset: p.offset, start: list()}
		if p.typ == "doc-start" {
			doc.start.push(p.sourceToken())
		}
		p.push(doc)
	default:
		p.emit(p.errorToken("Unexpected " + p.typ + " token in YAML stream"))
	}
}

func (p *parser) document(doc *token) {
	if doc.value != nil {
		p.lineEnd(doc)
		return
	}
	switch p.typ {
	case "doc-start":
		if findNonEmptyIndex(doc.start) != -1 {
			p.pop(nil)
			p.step()
		} else {
			doc.start.push(p.sourceToken())
		}
		return
	case "anchor", "tag", "space", "comment", "newline":
		doc.start.push(p.sourceToken())
		return
	}
	if bv := p.startBlockValue(doc); bv != nil {
		p.push(bv)
	} else {
		p.emit(p.errorToken("Unexpected " + p.typ + " token in YAML document"))
	}
}

func (p *parser) scalar(scalar *token) {
	if p.typ != "map-value-ind" {
		p.lineEnd(scalar)
		return
	}
	prev := getPrevProps(p.peek(2))
	start := getFirstKeyStartProps(prev)
	var sep *tokList
	if scalar.end != nil {
		sep = scalar.end
		sep.push(p.sourceToken())
		scalar.end = nil
	} else {
		sep = list(p.sourceToken())
	}
	p.onKeyLine = true
	p.stack[len(p.stack)-1] = &token{typ: "block-map", offset: scalar.offset, indent: scalar.indent, hasIndent: true,
		items: []*item{{start: start, key: scalar, sep: sep}}}
}

func (p *parser) blockScalar(scalar *token) {
	switch p.typ {
	case "space", "comment", "newline":
		scalar.props.push(p.sourceToken())
	case "scalar":
		scalar.source = p.source
		p.atNewLine = true
		p.indent = 0
		p.addNewLines()
		p.pop(nil)
	default:
		p.pop(nil)
		p.step()
	}
}

func (p *parser) addNewLines() {
	for i, c := range p.source {
		if c == '\n' {
			p.lineStarts = append(p.lineStarts, p.offset+i+1)
		}
	}
}

// endComment reports whether v has an end list whose last token is a comment.
func endComment(v *token) bool {
	return v.end != nil && len(v.end.a) > 0 && v.end.a[len(v.end.a)-1].typ == "comment"
}

func (p *parser) newMap(items ...*item) *token {
	return &token{typ: "block-map", offset: p.offset, indent: p.indent, hasIndent: true, items: items}
}

func (p *parser) blockMap(m *token) {
	it := m.items[len(m.items)-1]
	switch p.typ {
	case "newline":
		p.onKeyLine = false
		if it.value != nil {
			if endComment(it.value) {
				it.value.end.push(p.sourceToken())
			} else {
				m.items = append(m.items, &item{start: list(p.sourceToken())})
			}
		} else if it.sep != nil {
			it.sep.push(p.sourceToken())
		} else {
			it.start.push(p.sourceToken())
		}
		return
	case "space", "comment":
		if it.value != nil {
			m.items = append(m.items, &item{start: list(p.sourceToken())})
		} else if it.sep != nil {
			it.sep.push(p.sourceToken())
		} else {
			if p.atIndentedComment(it.start, m.indent) && len(m.items) >= 2 {
				prev := m.items[len(m.items)-2]
				if prev.value != nil && prev.value.end != nil {
					prev.value.end.push(it.start.a...)
					prev.value.end.push(p.sourceToken())
					m.items = m.items[:len(m.items)-1]
					return
				}
			}
			it.start.push(p.sourceToken())
		}
		return
	}
	if p.indent >= m.indent {
		atMapIndent := !p.onKeyLine && p.indent == m.indent
		atNextItem := atMapIndent && (it.sep != nil || it.explicitKey) && p.typ != "seq-item-ind"
		start := list()
		if atNextItem && it.sep != nil && it.value == nil {
			var nl []int
			for i, st := range it.sep.a {
				switch st.typ {
				case "newline":
					nl = append(nl, i)
				case "space":
				case "comment":
					if st.indent > m.indent {
						nl = nl[:0]
					}
				default:
					nl = nl[:0]
				}
			}
			if len(nl) >= 2 {
				start = it.sep.spliceFrom(nl[1])
			}
		}
		switch p.typ {
		case "anchor", "tag":
			if atNextItem || it.value != nil {
				start.push(p.sourceToken())
				m.items = append(m.items, &item{start: start})
				p.onKeyLine = true
			} else if it.sep != nil {
				it.sep.push(p.sourceToken())
			} else {
				it.start.push(p.sourceToken())
			}
			return
		case "explicit-key-ind":
			if it.sep == nil && !it.explicitKey {
				it.start.push(p.sourceToken())
				it.explicitKey = true
			} else if atNextItem || it.value != nil {
				start.push(p.sourceToken())
				m.items = append(m.items, &item{start: start, explicitKey: true})
			} else {
				p.push(p.newMap(&item{start: list(p.sourceToken()), explicitKey: true}))
			}
			p.onKeyLine = true
			return
		case "map-value-ind":
			if it.explicitKey {
				if it.sep == nil {
					if it.start.includes("newline") {
						it.key, it.sep = nil, list(p.sourceToken())
					} else {
						s := getFirstKeyStartProps(it.start)
						p.push(p.newMap(&item{start: s, sep: list(p.sourceToken())}))
					}
				} else if it.value != nil {
					m.items = append(m.items, &item{start: list(), sep: list(p.sourceToken())})
				} else if it.sep.includes("map-value-ind") {
					p.push(p.newMap(&item{start: start, sep: list(p.sourceToken())}))
				} else if isFlowToken(it.key) && !it.sep.includes("newline") {
					s := getFirstKeyStartProps(it.start)
					key, sep := it.key, it.sep
					sep.push(p.sourceToken())
					it.key, it.sep = nil, nil
					p.push(p.newMap(&item{start: s, key: key, sep: sep}))
				} else if len(start.a) > 0 {
					joined := list(it.sep.a[:len(it.sep.a):len(it.sep.a)]...)
					joined.push(start.a...)
					joined.push(p.sourceToken())
					it.sep = joined
				} else {
					it.sep.push(p.sourceToken())
				}
			} else {
				if it.sep == nil {
					it.key, it.sep = nil, list(p.sourceToken())
				} else if it.value != nil || atNextItem {
					m.items = append(m.items, &item{start: start, sep: list(p.sourceToken())})
				} else if it.sep.includes("map-value-ind") {
					p.push(p.newMap(&item{start: list(), sep: list(p.sourceToken())}))
				} else {
					it.sep.push(p.sourceToken())
				}
			}
			p.onKeyLine = true
			return
		case "alias", "scalar", "single-quoted-scalar", "double-quoted-scalar":
			fs := p.flowScalar(p.typ)
			if atNextItem || it.value != nil {
				m.items = append(m.items, &item{start: start, key: fs, sep: list()})
				p.onKeyLine = true
			} else if it.sep != nil {
				p.push(fs)
			} else {
				it.key, it.sep = fs, list()
				p.onKeyLine = true
			}
			return
		default:
			if bv := p.startBlockValue(m); bv != nil {
				if bv.typ == "block-seq" {
					if !it.explicitKey && it.sep != nil && !it.sep.includes("newline") {
						p.pop(p.errorToken("Unexpected block-seq-ind on same line with key"))
						return
					}
				} else if atMapIndent {
					m.items = append(m.items, &item{start: start})
				}
				p.push(bv)
				return
			}
		}
	}
	p.pop(nil)
	p.step()
}

func (p *parser) blockSequence(seq *token) {
	it := seq.items[len(seq.items)-1]
	switch p.typ {
	case "newline":
		if it.value != nil {
			if endComment(it.value) {
				it.value.end.push(p.sourceToken())
			} else {
				seq.items = append(seq.items, &item{start: list(p.sourceToken())})
			}
		} else {
			it.start.push(p.sourceToken())
		}
		return
	case "space", "comment":
		if it.value != nil {
			seq.items = append(seq.items, &item{start: list(p.sourceToken())})
		} else {
			if p.atIndentedComment(it.start, seq.indent) && len(seq.items) >= 2 {
				prev := seq.items[len(seq.items)-2]
				if prev.value != nil && prev.value.end != nil {
					prev.value.end.push(it.start.a...)
					prev.value.end.push(p.sourceToken())
					seq.items = seq.items[:len(seq.items)-1]
					return
				}
			}
			it.start.push(p.sourceToken())
		}
		return
	case "anchor", "tag":
		if it.value == nil && p.indent > seq.indent {
			it.start.push(p.sourceToken())
			return
		}
	case "seq-item-ind":
		if p.indent == seq.indent {
			if it.value != nil || it.start.includes("seq-item-ind") {
				seq.items = append(seq.items, &item{start: list(p.sourceToken())})
			} else {
				it.start.push(p.sourceToken())
			}
			return
		}
	}
	if p.indent > seq.indent {
		if bv := p.startBlockValue(seq); bv != nil {
			p.push(bv)
			return
		}
	}
	p.pop(nil)
	p.step()
}

func (p *parser) flowCollection(fc *token) {
	var it *item
	if len(fc.items) > 0 {
		it = fc.items[len(fc.items)-1]
	}
	if p.typ == "flow-error-end" {
		for {
			p.pop(nil)
			if top := p.peek(1); top == nil || top.typ != "flow-collection" {
				return
			}
		}
	}
	if len(fc.end.a) == 0 {
		switch p.typ {
		case "comma", "explicit-key-ind":
			if it == nil || it.sep != nil {
				fc.items = append(fc.items, &item{start: list(p.sourceToken())})
			} else {
				it.start.push(p.sourceToken())
			}
			return
		case "map-value-ind":
			if it == nil || it.value != nil {
				fc.items = append(fc.items, &item{start: list(), sep: list(p.sourceToken())})
			} else if it.sep != nil {
				it.sep.push(p.sourceToken())
			} else {
				it.key, it.sep = nil, list(p.sourceToken())
			}
			return
		case "space", "comment", "newline", "anchor", "tag":
			if it == nil || it.value != nil {
				fc.items = append(fc.items, &item{start: list(p.sourceToken())})
			} else if it.sep != nil {
				it.sep.push(p.sourceToken())
			} else {
				it.start.push(p.sourceToken())
			}
			return
		case "alias", "scalar", "single-quoted-scalar", "double-quoted-scalar":
			fs := p.flowScalar(p.typ)
			if it == nil || it.value != nil {
				fc.items = append(fc.items, &item{start: list(), key: fs, sep: list()})
			} else if it.sep != nil {
				p.push(fs)
			} else {
				it.key, it.sep = fs, list()
			}
			return
		case "flow-map-end", "flow-seq-end":
			fc.end.push(p.sourceToken())
			return
		}
		if bv := p.startBlockValue(fc); bv != nil {
			p.push(bv)
		} else {
			p.pop(nil)
			p.step()
		}
		return
	}
	parent := p.peek(2)
	if parent.typ == "block-map" &&
		((p.typ == "map-value-ind" && parent.indent == fc.indent) ||
			(p.typ == "newline" && parent.items[len(parent.items)-1].sep == nil)) {
		p.pop(nil)
		p.step()
	} else if p.typ == "map-value-ind" && parent.typ != "flow-collection" {
		prev := getPrevProps(parent)
		start := getFirstKeyStartProps(prev)
		fixFlowSeqItems(fc)
		sep := fc.end.spliceFrom(1)
		sep.push(p.sourceToken())
		p.onKeyLine = true
		p.stack[len(p.stack)-1] = &token{typ: "block-map", offset: fc.offset, indent: fc.indent, hasIndent: true,
			items: []*item{{start: start, key: fc, sep: sep}}}
	} else {
		p.lineEnd(fc)
	}
}

func (p *parser) flowScalar(typ string) *token {
	p.addNewLines()
	return &token{typ: typ, offset: p.offset, indent: p.indent, hasIndent: true, source: p.source, hasSource: true}
}

func (p *parser) startBlockValue(parent *token) *token {
	collection := func(typ string) *token {
		return &token{typ: typ, offset: p.offset, indent: p.indent, hasIndent: true}
	}
	switch p.typ {
	case "alias", "scalar", "single-quoted-scalar", "double-quoted-scalar":
		return p.flowScalar(p.typ)
	case "block-scalar-header":
		t := collection("block-scalar")
		t.props, t.hasSource = list(p.sourceToken()), true
		return t
	case "flow-map-start", "flow-seq-start":
		t := collection("flow-collection")
		t.flowStart, t.end = p.sourceToken(), list()
		return t
	case "seq-item-ind":
		t := collection("block-seq")
		t.items = []*item{{start: list(p.sourceToken())}}
		return t
	case "explicit-key-ind":
		p.onKeyLine = true
		start := getFirstKeyStartProps(getPrevProps(parent))
		start.push(p.sourceToken())
		return p.newMap(&item{start: start, explicitKey: true})
	case "map-value-ind":
		p.onKeyLine = true
		start := getFirstKeyStartProps(getPrevProps(parent))
		return p.newMap(&item{start: start, sep: list(p.sourceToken())})
	}
	return nil
}

func (p *parser) atIndentedComment(start *tokList, indent int) bool {
	if p.typ != "comment" || p.indent <= indent {
		return false
	}
	for _, st := range start.a {
		if st.typ != "newline" && st.typ != "space" {
			return false
		}
	}
	return true
}

func (p *parser) documentEnd(docEnd *token) {
	if p.typ != "doc-mode" {
		if docEnd.end != nil {
			docEnd.end.push(p.sourceToken())
		} else {
			docEnd.end = list(p.sourceToken())
		}
		if p.typ == "newline" {
			p.pop(nil)
		}
	}
}

func (p *parser) lineEnd(t *token) {
	switch p.typ {
	case "comma", "doc-start", "doc-end", "flow-seq-end", "flow-map-end", "map-value-ind":
		p.pop(nil)
		p.step()
		return
	case "newline":
		p.onKeyLine = false
	}
	if t.end != nil {
		t.end.push(p.sourceToken())
	} else {
		t.end = list(p.sourceToken())
	}
	if p.typ == "newline" {
		p.pop(nil)
	}
}
