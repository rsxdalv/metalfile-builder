package yaml

import (
	"regexp"
	"strings"

	"metalfile-mcp/internal/jsval"
)

type kind int

const (
	kScalar kind = iota
	kMap
	kSeq
	kAlias
	kPair
)

// node is a composed YAML node. Comments are only recorded as present or not:
// they never reach the server's output, but they shift some positions.
type node struct {
	kind      kind
	rng       [3]int
	tag       string
	anchor    string
	hasAnchor bool
	commented bool
	value     any     // scalar
	plain     bool    // scalar written without quotes or block style
	merge     bool    // scalar produced by the merge tag
	items     []*node // map, seq
	class     string  // "", "set", "omap", "pairs"
	key, val  *node   // pair
	source    string  // alias name
}

// jsError is an exception the original would have thrown.
type jsError struct{ msg string }

func (e *jsError) Error() string { return e.msg }

func throw(msg string) { panic(&jsError{msg}) }

type parseError struct {
	pos     [2]int
	message string
}

type errorFunc func(pos [2]int, message string)

func tokPos(t *token) [2]int {
	if t.hasSource {
		return [2]int{t.offset, t.offset + len(t.source)}
	}
	return [2]int{t.offset, t.offset + 1}
}

func numPos(n int) [2]int { return [2]int{n, n + 1} }

func rngPos(r [3]int) [2]int { return [2]int{r[0], r[1]} }

type directives struct {
	docStart       bool
	explicit       bool
	version        string
	tags           map[string]string
	atNextDocument bool
}

func defaultTags() map[string]string { return map[string]string{"!!": "tag:yaml.org,2002:"} }

func (d *directives) atDocument() *directives {
	res := &directives{explicit: d.explicit, version: d.version, tags: map[string]string{}}
	for k, v := range d.tags {
		res.tags[k] = v
	}
	switch d.version {
	case "1.1":
		d.atNextDocument = true
	case "1.2":
		d.atNextDocument = false
		d.explicit, d.version, d.tags = false, "1.2", defaultTags()
	}
	return res
}

var yamlVersion = regexp.MustCompile(`^\d+\.\d+$`)

// jsSpace is what String.prototype.trim removes.
const jsSpace = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

// add handles a directive line; errors that the original only warns about are
// dropped.
func (d *directives) add(line string, onError func(offset int, message string)) {
	if d.atNextDocument {
		d.explicit, d.version, d.tags = false, "1.1", defaultTags()
		d.atNextDocument = false
	}
	parts := regexp.MustCompile(`[ \t]+`).Split(strings.Trim(line, jsSpace), -1)
	name, parts := parts[0], parts[1:]
	switch name {
	case "%TAG":
		if len(parts) != 2 {
			onError(0, "%TAG directive should contain exactly two parts")
			if len(parts) < 2 {
				return
			}
		}
		d.tags[parts[0]] = parts[1]
	case "%YAML":
		d.explicit = true
		if len(parts) != 1 {
			onError(0, "%YAML directive should contain exactly one part")
			return
		}
		if v := parts[0]; v == "1.1" || v == "1.2" {
			d.version = v
		} else if !yamlVersion.MatchString(v) {
			onError(6, "Unsupported YAML version "+v)
		}
	}
}

func decodeURIComponent(s string) (string, bool) {
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			out = append(out, s[i])
			continue
		}
		var bytes []byte
		for {
			if i+2 >= len(s) || !isHex(rune(s[i+1])) || !isHex(rune(s[i+2])) {
				return "", false
			}
			hex := func(c byte) byte {
				if c <= '9' {
					return c - '0'
				}
				return c | 0x20 - 'a' + 10
			}
			bytes = append(bytes, hex(s[i+1])<<4|hex(s[i+2]))
			want := 1
			switch b := bytes[0]; {
			case b < 0x80:
			case b&0xE0 == 0xC0:
				want = 2
			case b&0xF0 == 0xE0:
				want = 3
			case b&0xF8 == 0xF0:
				want = 4
			default:
				return "", false
			}
			if len(bytes) == want {
				break
			}
			i += 3
			if i >= len(s) || s[i] != '%' {
				return "", false
			}
		}
		if jsval.DecodeUTF8(bytes) != string(bytes) {
			return "", false
		}
		out = append(out, bytes...)
		i += 2
	}
	return string(out), true
}

var tagSplit = regexp.MustCompile(`(?s)^(.*!)([^!]*)$`)

// tagName resolves a tag token; "" means no usable tag.
func (d *directives) tagName(source string, onError func(string)) string {
	if source == "!" {
		return "!"
	}
	if !strings.HasPrefix(source, "!") {
		onError("Not a valid tag: " + source)
		return ""
	}
	if len(source) > 1 && source[1] == '<' {
		u := jsval.ToUTF16(source)
		verbatim := ""
		if len(u) > 3 {
			verbatim = jsval.FromUTF16(u[2 : len(u)-1])
		}
		if verbatim == "!" || verbatim == "!!" {
			onError("Verbatim tags aren't resolved, so " + source + " is invalid.")
			return ""
		}
		if source[len(source)-1] != '>' {
			onError("Verbatim tags must end with a >")
		}
		return verbatim
	}
	m := tagSplit.FindStringSubmatch(source)
	handle, suffix := m[1], m[2]
	if suffix == "" {
		onError("The " + source + " tag has no suffix")
	}
	if prefix := d.tags[handle]; prefix != "" {
		dec, ok := decodeURIComponent(suffix)
		if !ok {
			onError("URIError: URI malformed")
			return ""
		}
		return prefix + dec
	}
	if handle == "!" {
		return source // local tag
	}
	onError("Could not resolve tag: " + source)
	return ""
}

type props struct {
	comma            *token
	found            *token
	comment          string
	hasNewline       bool
	anchor           *token
	tag              *token
	newlineAfterProp *token
	end              int
	start            int
}

type propsOpts struct {
	flow           string
	indicator      string
	next           *token
	offset         int
	parentIndent   int
	startOnNewline bool
}

const tagAnchorSpace = "Tags and anchors must be separated from the next token by white space"

func resolveProps(tokens *tokList, o propsOpts, onError errorFunc) props {
	var p props
	atNewline, hasSpace := o.startOnNewline, o.startOnNewline
	commentSep := ""
	reqSpace := false
	var tab *token
	start := -1
	var toks []*token
	if tokens != nil {
		toks = tokens.a
	}
	for _, t := range toks {
		if reqSpace {
			if t.typ != "space" && t.typ != "newline" && t.typ != "comma" {
				onError(numPos(t.offset), tagAnchorSpace)
			}
			reqSpace = false
		}
		if tab != nil {
			if atNewline && t.typ != "comment" && t.typ != "newline" {
				onError(tokPos(tab), "Tabs are not allowed as indentation")
			}
			tab = nil
		}
		bad := false
		switch t.typ {
		case "space":
			if o.flow == "" && (o.indicator != "doc-start" || o.next == nil || o.next.typ != "flow-collection") && indexFrom(t.source, '\t', 0) >= 0 {
				tab = t
			}
			hasSpace = true
		case "comment":
			if !hasSpace {
				onError(tokPos(t), "Comments must be separated from other tokens by white space characters")
			}
			cb := jsval.FromUTF16(substring(t.source, 1, len(t.source)))
			if cb == "" {
				cb = " "
			}
			if p.comment == "" {
				p.comment = cb
			} else {
				p.comment += commentSep + cb
			}
			commentSep = ""
			atNewline = false
		case "newline":
			if atNewline {
				if p.comment != "" {
					p.comment += jsval.FromUTF16(t.source)
				}
			} else {
				commentSep += jsval.FromUTF16(t.source)
			}
			atNewline = true
			p.hasNewline = true
			if p.anchor != nil || p.tag != nil {
				p.newlineAfterProp = t
			}
			hasSpace = true
		case "anchor":
			if p.anchor != nil {
				onError(tokPos(t), "A node can have at most one anchor")
			}
			p.anchor = t
			if start < 0 {
				start = t.offset
			}
			atNewline, hasSpace, reqSpace = false, false, true
		case "tag":
			if p.tag != nil {
				onError(tokPos(t), "A node can have at most one tag")
			}
			p.tag = t
			if start < 0 {
				start = t.offset
			}
			atNewline, hasSpace, reqSpace = false, false, true
		case o.indicator:
			if p.anchor != nil || p.tag != nil {
				onError(tokPos(t), "Anchors and tags must be after the "+jsval.FromUTF16(t.source)+" indicator")
			}
			if p.found != nil {
				where := o.flow
				if where == "" {
					where = "collection"
				}
				onError(tokPos(t), "Unexpected "+jsval.FromUTF16(t.source)+" in "+where)
			}
			p.found = t
			atNewline = o.indicator == "seq-item-ind" || o.indicator == "explicit-key-ind"
			hasSpace = false
		case "comma":
			if o.flow != "" {
				if p.comma != nil {
					onError(tokPos(t), "Unexpected , in "+o.flow)
				}
				p.comma = t
				atNewline, hasSpace = false, false
			} else {
				bad = true
			}
		default:
			bad = true
		}
		if bad {
			onError(tokPos(t), "Unexpected "+t.typ+" token")
			atNewline, hasSpace = false, false
		}
	}
	p.end = o.offset
	if len(toks) > 0 {
		last := toks[len(toks)-1]
		p.end = last.offset + len(last.source)
	}
	n := o.next
	if reqSpace && n != nil && n.typ != "space" && n.typ != "newline" && n.typ != "comma" && (n.typ != "scalar" || len(n.source) != 0) {
		onError(numPos(n.offset), tagAnchorSpace)
	}
	if tab != nil && ((atNewline && tab.indent <= o.parentIndent) || (n != nil && (n.typ == "block-map" || n.typ == "block-seq"))) {
		onError(tokPos(tab), "Tabs are not allowed as indentation")
	}
	if start < 0 {
		start = p.end
	}
	p.start = start
	return p
}

func resolveEnd(end []*token, offset int, reqSpace bool, onError errorFunc) (bool, int) {
	comment, hasSpace := false, false
	for _, t := range end {
		switch t.typ {
		case "space":
			hasSpace = true
		case "comment":
			if reqSpace && !hasSpace {
				onError(tokPos(t), "Comments must be separated from other tokens by white space characters")
			}
			comment = true
		case "newline":
			hasSpace = true
		default:
			onError(tokPos(t), "Unexpected "+t.typ+" at node end")
		}
		offset += len(t.source)
	}
	return comment, offset
}

func tokens(l *tokList) []*token {
	if l == nil {
		return nil
	}
	return l.a
}

func containsNewline(key *token) bool {
	if key == nil {
		return false
	}
	switch key.typ {
	case "alias", "scalar", "double-quoted-scalar", "single-quoted-scalar":
		if indexFrom(key.source, '\n', 0) >= 0 {
			return true
		}
		return key.end.includes("newline")
	case "flow-collection":
		for _, it := range key.items {
			if it.start.includes("newline") || it.sep.includes("newline") || containsNewline(it.key) || containsNewline(it.value) {
				return true
			}
		}
		return false
	}
	return true
}

func emptyScalarPosition(offset int, before *tokList) int {
	if before == nil {
		return offset
	}
	for i := len(before.a) - 1; i >= 0; i-- {
		switch st := before.a[i]; st.typ {
		case "space", "comment", "newline":
			offset -= len(st.source)
			continue
		}
		for i++; i < len(before.a) && before.a[i].typ == "space"; i++ {
			offset += len(before.a[i].source)
		}
		break
	}
	return offset
}

func sameValue(a, b *node) bool {
	if a == b {
		return true
	}
	if a.kind != kScalar || b.kind != kScalar {
		return false
	}
	switch a.value.(type) {
	case nil, bool, float64, string:
		switch b.value.(type) {
		case nil, bool, float64, string:
			return a.value == b.value // NaN differs from itself, as with ===
		}
	}
	return false
}

// keySet finds duplicate mapping keys without the original's quadratic scan.
type keySet map[any]bool

func (s keySet) has(n *node) bool {
	if n.kind != kScalar {
		return false
	}
	switch n.value.(type) {
	case nil, bool, float64, string:
		return s[n.value]
	}
	return false
}

func (s keySet) add(n *node) {
	if n.kind != kScalar {
		return
	}
	switch n.value.(type) {
	case nil, bool, float64, string:
		s[n.value] = true
	}
}

// maxDepth stands in for the original's stack overflow on deep nesting. Node
// overflowed at roughly 770 to 920 levels, depending on the kind of collection.
const maxDepth = 800

type composer struct {
	errors     []parseError
	directives *directives
	depth      int
}

type docCtx struct {
	atKey      bool
	atRoot     bool
	directives *directives
	version    string // selects the schema
}

func (c *composer) onError(pos [2]int, message string) {
	c.errors = append(c.errors, parseError{pos, message})
}

func (c *composer) composeNode(ctx *docCtx, t *token, p *props, onError errorFunc) *node {
	c.depth++
	defer func() { c.depth-- }()
	if c.depth > maxDepth {
		throw("Maximum call stack size exceeded")
	}
	var n *node
	switch t.typ {
	case "alias":
		n = composeAlias(t, onError)
		if p.anchor != nil || p.tag != nil {
			onError(tokPos(t), "An alias node must not specify any properties")
		}
	case "scalar", "single-quoted-scalar", "double-quoted-scalar", "block-scalar":
		n = composeScalar(ctx, t, p.tag, onError)
		if p.anchor != nil {
			n.anchor, n.hasAnchor = anchorName(p.anchor), true
		}
	case "block-map", "block-seq", "flow-collection":
		n = c.composeCollection(ctx, t, p, onError)
		if p.anchor != nil {
			n.anchor, n.hasAnchor = anchorName(p.anchor), true
		}
	default:
		message := t.message
		if t.typ != "error" {
			message = "Unsupported token (type: " + t.typ + ")"
		}
		onError(tokPos(t), message)
		n = c.composeEmptyNode(ctx, t.offset, nil, p, onError)
	}
	if p.anchor != nil && n.hasAnchor && n.anchor == "" {
		onError(tokPos(p.anchor), "Anchor cannot be an empty string")
	}
	if p.comment != "" {
		n.commented = true
	}
	return n
}

func anchorName(t *token) string { return jsval.FromUTF16(substring(t.source, 1, len(t.source))) }

func (c *composer) composeEmptyNode(ctx *docCtx, offset int, before *tokList, p *props, onError errorFunc) *node {
	t := &token{typ: "scalar", offset: emptyScalarPosition(offset, before), indent: -1, hasIndent: true, hasSource: true}
	n := composeScalar(ctx, t, p.tag, onError)
	if p.anchor != nil {
		n.anchor, n.hasAnchor = anchorName(p.anchor), true
		if n.anchor == "" {
			onError(tokPos(p.anchor), "Anchor cannot be an empty string")
		}
	}
	if p.comment != "" {
		n.commented = true
		n.rng[2] = p.end
	}
	return n
}

func composeAlias(t *token, onError errorFunc) *node {
	name := anchorName(t)
	n := &node{kind: kAlias, source: name}
	if name == "" {
		onError(numPos(t.offset), "Alias cannot be an empty string")
	}
	valueEnd := t.offset + len(t.source)
	comment, reEnd := resolveEnd(tokens(t.end), valueEnd, true, onError)
	n.rng = [3]int{t.offset, valueEnd, reEnd}
	n.commented = comment
	return n
}

func (c *composer) composeCollection(ctx *docCtx, t *token, p *props, onError errorFunc) *node {
	tagToken := p.tag
	tagName := ""
	if tagToken != nil {
		tagName = ctx.directives.tagName(jsval.FromUTF16(tagToken.source), func(m string) { onError(tokPos(tagToken), m) })
	}
	if t.typ == "block-seq" {
		last := p.anchor
		if last == nil || (tagToken != nil && p.anchor.offset <= tagToken.offset) {
			last = tagToken
		}
		if last != nil && (p.newlineAfterProp == nil || p.newlineAfterProp.offset < last.offset) {
			onError(tokPos(last), "Missing newline after block sequence props")
		}
	}
	expType := "seq"
	if t.typ == "block-map" || (t.typ == "flow-collection" && len(t.flowStart.source) == 1 && t.flowStart.source[0] == '{') {
		expType = "map"
	}
	// set, omap and pairs are the only other collection tags in either schema.
	class := ""
	switch {
	case tagName == "tag:yaml.org,2002:set" && expType == "map":
		class = "set"
	case tagName == "tag:yaml.org,2002:omap" && expType == "seq":
		class = "omap"
	case tagName == "tag:yaml.org,2002:pairs" && expType == "seq":
		class = "pairs"
	}
	var n *node
	switch t.typ {
	case "block-map":
		n = c.resolveBlockMap(ctx, t, onError)
	case "block-seq":
		n = c.resolveBlockSeq(ctx, t, onError)
	default:
		n = c.resolveFlowCollection(ctx, t, onError)
	}
	if tagName != "" && tagName != "!" {
		n.tag = tagName
	}
	tagError := func(m string) { onError(tokPos(tagToken), m) }
	switch class {
	case "set":
		if allNullValues(n) {
			n.class = class
		} else {
			tagError("Set items must all have null values")
		}
	case "omap":
		resolvePairs(n, tagError)
		var seen []any
		for _, it := range n.items {
			if it.key.kind != kScalar {
				continue
			}
			dup := false
			for _, v := range seen {
				if sameValueZero(v, it.key.value) {
					dup = true
				}
			}
			if dup {
				tagError("Ordered maps must not include duplicate keys: " + scalarString(it.key.value))
			} else {
				seen = append(seen, it.key.value)
			}
		}
		n.class = class
	case "pairs":
		resolvePairs(n, tagError)
		n.class = class
	}
	return n
}

func allNullValues(n *node) bool {
	for _, p := range n.items {
		v := p.val
		if v == nil {
			continue
		}
		if !(v.kind == kScalar && v.value == nil && !v.commented && v.tag == "") {
			return false
		}
	}
	return true
}

func resolvePairs(seq *node, onError func(string)) {
	for i, it := range seq.items {
		switch {
		case it.kind == kPair:
			continue
		case it.kind == kMap:
			if len(it.items) > 1 {
				onError("Each pair must have its own sequence indicator")
			}
			if len(it.items) > 0 {
				seq.items[i] = it.items[0]
			} else {
				seq.items[i] = &node{kind: kPair, key: &node{kind: kScalar}}
			}
		default:
			seq.items[i] = &node{kind: kPair, key: it}
		}
	}
}

const startColMsg = "All mapping items must start at the same column"

func (c *composer) resolveBlockMap(ctx *docCtx, bm *token, onError errorFunc) *node {
	m := &node{kind: kMap}
	ctx.atRoot = false
	offset := bm.offset
	commentEnd := -1
	keys := keySet{}
	for _, it := range bm.items {
		start, key, sep, value := it.start, it.key, it.sep, it.value
		next := key
		if next == nil && sep != nil && len(sep.a) > 0 {
			next = sep.a[0]
		}
		keyProps := resolveProps(start, propsOpts{indicator: "explicit-key-ind", next: next, offset: offset, parentIndent: bm.indent, startOnNewline: true}, onError)
		implicitKey := keyProps.found == nil
		if implicitKey {
			if key != nil {
				if key.typ == "block-seq" {
					onError(numPos(offset), "A block sequence may not be used as an implicit map key")
				} else if key.hasIndent && key.indent != bm.indent {
					onError(numPos(offset), startColMsg)
				}
			}
			if keyProps.anchor == nil && keyProps.tag == nil && sep == nil {
				commentEnd = keyProps.end
				continue
			}
			if keyProps.newlineAfterProp != nil || containsNewline(key) {
				at := key
				if at == nil {
					at = start.a[len(start.a)-1]
				}
				onError(tokPos(at), "Implicit keys need to be on a single line")
			}
		} else if keyProps.found.indent != bm.indent {
			onError(numPos(offset), startColMsg)
		}
		ctx.atKey = true
		keyStart := keyProps.end
		var keyNode *node
		if key != nil {
			keyNode = c.composeNode(ctx, key, &keyProps, onError)
		} else {
			keyNode = c.composeEmptyNode(ctx, keyStart, start, &keyProps, onError)
		}
		ctx.atKey = false
		if keys.has(keyNode) {
			onError(numPos(keyStart), "Map keys must be unique")
		}
		var vnext *token = value
		valueProps := resolveProps(sep, propsOpts{indicator: "map-value-ind", next: vnext, offset: keyNode.rng[2], parentIndent: bm.indent,
			startOnNewline: key == nil || key.typ == "block-scalar"}, onError)
		offset = valueProps.end
		if valueProps.found != nil {
			if implicitKey {
				if value != nil && value.typ == "block-map" && !valueProps.hasNewline {
					onError(numPos(offset), "Nested mappings are not allowed in compact mappings")
				}
				if keyProps.start < valueProps.found.offset-1024 {
					onError(rngPos(keyNode.rng), "The : indicator must be at most 1024 chars after the start of an implicit block mapping key")
				}
			}
			var valueNode *node
			if value != nil {
				valueNode = c.composeNode(ctx, value, &valueProps, onError)
			} else {
				valueNode = c.composeEmptyNode(ctx, offset, sep, &valueProps, onError)
			}
			offset = valueNode.rng[2]
			m.items = append(m.items, &node{kind: kPair, key: keyNode, val: valueNode})
		} else {
			if implicitKey {
				onError(rngPos(keyNode.rng), "Implicit map keys need to be followed by map values")
			}
			if valueProps.comment != "" {
				keyNode.commented = true
			}
			m.items = append(m.items, &node{kind: kPair, key: keyNode})
		}
		keys.add(keyNode)
	}
	if commentEnd > 0 && commentEnd < offset {
		onError(numPos(commentEnd), "Map comment with trailing content")
	}
	end := offset
	if commentEnd >= 0 {
		end = commentEnd
	}
	m.rng = [3]int{bm.offset, offset, end}
	return m
}

func (c *composer) resolveBlockSeq(ctx *docCtx, bs *token, onError errorFunc) *node {
	seq := &node{kind: kSeq}
	ctx.atRoot = false
	ctx.atKey = false
	offset := bs.offset
	commentEnd := -1
	for _, it := range bs.items {
		start, value := it.start, it.value
		p := resolveProps(start, propsOpts{indicator: "seq-item-ind", next: value, offset: offset, parentIndent: bs.indent, startOnNewline: true}, onError)
		if p.found == nil {
			if p.anchor != nil || p.tag != nil || value != nil {
				if value != nil && value.typ == "block-seq" {
					onError(numPos(p.end), "All sequence items must start at the same column")
				} else {
					onError(numPos(offset), "Sequence item without - indicator")
				}
			} else {
				commentEnd = p.end
				continue
			}
		}
		var n *node
		if value != nil {
			n = c.composeNode(ctx, value, &p, onError)
		} else {
			n = c.composeEmptyNode(ctx, p.end, start, &p, onError)
		}
		offset = n.rng[2]
		seq.items = append(seq.items, n)
	}
	end := offset
	if commentEnd >= 0 {
		end = commentEnd
	}
	seq.rng = [3]int{bs.offset, offset, end}
	return seq
}

func isBlock(t *token) bool { return t != nil && (t.typ == "block-map" || t.typ == "block-seq") }

func (c *composer) resolveFlowCollection(ctx *docCtx, fc *token, onError errorFunc) *node {
	const blockMsg = "Block collections are not allowed within flow collections"
	isMap := len(fc.flowStart.source) == 1 && fc.flowStart.source[0] == '{'
	fcName, expectedEnd := "flow sequence", "]"
	coll := &node{kind: kSeq}
	if isMap {
		fcName, expectedEnd = "flow map", "}"
		coll.kind = kMap
	}
	atRoot := ctx.atRoot
	ctx.atRoot = false
	ctx.atKey = false
	offset := fc.offset + len(fc.flowStart.source)
	keys := keySet{}
	for i, it := range fc.items {
		start, key, sep, value := it.start, it.key, it.sep, it.value
		next := key
		if next == nil && sep != nil && len(sep.a) > 0 {
			next = sep.a[0]
		}
		p := resolveProps(start, propsOpts{flow: fcName, indicator: "explicit-key-ind", next: next, offset: offset, parentIndent: fc.indent}, onError)
		if p.found == nil {
			if p.anchor == nil && p.tag == nil && sep == nil && value == nil {
				if i == 0 && p.comma != nil {
					onError(tokPos(p.comma), "Unexpected , in "+fcName)
				} else if i < len(fc.items)-1 {
					onError(numPos(p.start), "Unexpected empty item in "+fcName)
				}
				if p.comment != "" {
					coll.commented = true
				}
				offset = p.end
				continue
			}
			if !isMap && containsNewline(key) {
				onError(tokPos(key), "Implicit keys of flow sequence pairs need to be on a single line")
			}
		}
		if i == 0 {
			if p.comma != nil {
				onError(tokPos(p.comma), "Unexpected , in "+fcName)
			}
		} else {
			if p.comma == nil {
				onError(numPos(p.start), "Missing , between "+fcName+" items")
			}
			if p.comment != "" {
				prevItemComment := ""
			loop:
				for _, st := range start.a {
					switch st.typ {
					case "comma", "space":
					case "comment":
						prevItemComment = jsval.FromUTF16(substring(st.source, 1, len(st.source)))
						break loop
					default:
						break loop
					}
				}
				if prevItemComment != "" {
					if len(coll.items) == 0 {
						throw("Cannot read properties of undefined (reading 'comment')")
					}
					prev := coll.items[len(coll.items)-1]
					if prev.kind == kPair {
						if prev.val != nil {
							prev = prev.val
						} else {
							prev = prev.key
						}
					}
					prev.commented = true
					rest := jsval.ToUTF16(p.comment)
					p.comment = jsval.FromUTF16(substring(rest, jsval.Len16(prevItemComment)+1, len(rest)))
				}
			}
		}
		if !isMap && sep == nil && p.found == nil {
			var valueNode *node
			if value != nil {
				valueNode = c.composeNode(ctx, value, &p, onError)
			} else {
				valueNode = c.composeEmptyNode(ctx, p.end, nil, &p, onError)
			}
			coll.items = append(coll.items, valueNode)
			offset = valueNode.rng[2]
			if isBlock(value) {
				onError(rngPos(valueNode.rng), blockMsg)
			}
			continue
		}
		ctx.atKey = true
		keyStart := p.end
		var keyNode *node
		if key != nil {
			keyNode = c.composeNode(ctx, key, &p, onError)
		} else {
			keyNode = c.composeEmptyNode(ctx, keyStart, start, &p, onError)
		}
		if isBlock(key) {
			onError(rngPos(keyNode.rng), blockMsg)
		}
		ctx.atKey = false
		valueProps := resolveProps(sep, propsOpts{flow: fcName, indicator: "map-value-ind", next: value, offset: keyNode.rng[2], parentIndent: fc.indent}, onError)
		if valueProps.found != nil {
			if !isMap && p.found == nil {
				for _, st := range tokens(sep) {
					if st == valueProps.found {
						break
					}
					if st.typ == "newline" {
						onError(tokPos(st), "Implicit keys of flow sequence pairs need to be on a single line")
						break
					}
				}
				if p.start < valueProps.found.offset-1024 {
					onError(tokPos(valueProps.found), "The : indicator must be at most 1024 chars after the start of an implicit flow sequence key")
				}
			}
		} else if value != nil {
			if value.hasSource && at(value.source, 0) == ':' {
				onError(tokPos(value), "Missing space after : in "+fcName)
			} else {
				onError(numPos(valueProps.start), "Missing , or : between "+fcName+" items")
			}
		}
		var valueNode *node
		if value != nil {
			valueNode = c.composeNode(ctx, value, &valueProps, onError)
		} else if valueProps.found != nil {
			valueNode = c.composeEmptyNode(ctx, valueProps.end, sep, &valueProps, onError)
		}
		if valueNode != nil {
			if isBlock(value) {
				onError(rngPos(valueNode.rng), blockMsg)
			}
		} else if valueProps.comment != "" {
			keyNode.commented = true
		}
		pair := &node{kind: kPair, key: keyNode, val: valueNode}
		if isMap {
			if keys.has(keyNode) {
				onError(numPos(keyStart), "Map keys must be unique")
			}
			coll.items = append(coll.items, pair)
			keys.add(keyNode)
		} else {
			end := keyNode
			if valueNode != nil {
				end = valueNode
			}
			m := &node{kind: kMap, items: []*node{pair}, rng: [3]int{keyNode.rng[0], end.rng[1], end.rng[2]}}
			coll.items = append(coll.items, m)
		}
		if valueNode != nil {
			offset = valueNode.rng[2]
		} else {
			offset = valueProps.end
		}
	}
	var ce *token
	var ee []*token
	if len(fc.end.a) > 0 {
		ce, ee = fc.end.a[0], fc.end.a[1:]
	}
	cePos := offset
	if ce != nil && jsval.FromUTF16(ce.source) == expectedEnd {
		cePos = ce.offset + len(ce.source)
	} else {
		name := strings.ToUpper(fcName[:1]) + fcName[1:]
		if atRoot {
			onError(numPos(offset), name+" must end with a "+expectedEnd)
		} else {
			onError(numPos(offset), name+" in block collection must be sufficiently indented and end with a "+expectedEnd)
		}
		if ce != nil && len(ce.source) != 1 {
			ee = append([]*token{ce}, ee...)
		}
	}
	if len(ee) > 0 {
		comment, end := resolveEnd(ee, cePos, true, onError)
		if comment {
			coll.commented = true
		}
		coll.rng = [3]int{fc.offset, cePos, end}
	} else {
		coll.rng = [3]int{fc.offset, cePos, cePos}
	}
	return coll
}

type document struct {
	contents *node // nil only for a stream without a document
	docStart bool
	version  string
	errors   []parseError
	start    int
	end      int
}

func (c *composer) composeDoc(t *token) *document {
	d := c.directives.atDocument()
	version := "1.2"
	if d.explicit {
		version = d.version
	}
	doc := &document{version: version, start: t.offset}
	ctx := &docCtx{atRoot: true, directives: d, version: version}
	next := t.value
	if next == nil && t.end != nil && len(t.end.a) > 0 {
		next = t.end.a[0]
	}
	p := resolveProps(t.start, propsOpts{indicator: "doc-start", next: next, offset: t.offset, startOnNewline: true}, c.onError)
	if p.found != nil {
		doc.docStart = true
		if t.value != nil && isBlock(t.value) && !p.hasNewline {
			c.onError(numPos(p.end), "Block collection cannot start on same line with directives-end marker")
		}
	}
	if t.value != nil {
		doc.contents = c.composeNode(ctx, t.value, &p, c.onError)
	} else {
		doc.contents = c.composeEmptyNode(ctx, p.end, t.start, &p, c.onError)
	}
	contentEnd := doc.contents.rng[2]
	_, end := resolveEnd(tokens(t.end), contentEnd, false, c.onError)
	doc.end = end
	return doc
}

// parseDocument returns the first document of the stream, as the original's
// parseDocument does.
func parseDocument(source []uint16) (*document, []int) {
	toks, lineStarts := parseTokens(source)
	c := &composer{directives: &directives{version: "1.2", tags: defaultTags()}}
	var doc *document
	atDirectives := false
	finish := func() *document {
		doc.errors = append(doc.errors, c.errors...)
		c.errors = nil
		return doc
	}
	for _, t := range toks {
		switch t.typ {
		case "directive":
			c.directives.add(jsval.FromUTF16(t.source), func(offset int, message string) {
				pos := tokPos(t)
				pos[0] += offset
				c.onError(pos, message)
			})
			atDirectives = true
		case "document":
			d := c.composeDoc(t)
			if atDirectives && !d.docStart {
				c.onError(tokPos(t), "Missing directives-end/doc-start indicator line")
			}
			d.errors, c.errors = c.errors, nil
			atDirectives = false
			if doc != nil {
				doc.errors = append(doc.errors, parseError{[2]int{d.start, d.contents.rng[2]},
					"Source contains multiple documents; please use YAML.parseAllDocuments()"})
				return doc, lineStarts
			}
			doc = d
		case "byte-order-mark", "space", "comment", "newline":
		case "error":
			message := t.message
			if len(t.source) > 0 {
				message += ": " + jsval.Quote(jsval.FromUTF16(t.source))
			}
			e := parseError{tokPos(t), message}
			if atDirectives || doc == nil {
				c.errors = append(c.errors, e)
			} else {
				doc.errors = append(doc.errors, e)
			}
		case "doc-end":
			if doc == nil {
				c.onError(tokPos(t), "Unexpected doc-end without preceding document")
				continue
			}
			_, end := resolveEnd(tokens(t.end), t.offset+len(t.source), true, c.onError)
			finish()
			doc.end = end
		default:
			c.onError(tokPos(t), "Unsupported token "+t.typ)
		}
	}
	if doc != nil {
		return finish(), lineStarts
	}
	doc = &document{version: "1.2", end: len(source)}
	if c.directives.explicit {
		doc.version = c.directives.version
	}
	if atDirectives {
		c.onError(numPos(len(source)), "Missing directives-end indicator line")
	}
	return finish(), lineStarts
}
