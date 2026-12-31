package yaml

import (
	"math"
	"strconv"
	"strings"

	"metalfile-mcp/internal/jsval"
)

// Parse is YAML.parse(src): the value of the first document, or an error whose
// message matches the original's. Objects are *jsval.Object.
func Parse(src string) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(*jsError)
			if !ok {
				panic(r)
			}
			result, err = nil, e
		}
	}()
	source := jsval.ToUTF16(src)
	doc, lineStarts := parseDocument(source)
	if len(doc.errors) > 0 {
		return nil, &jsError{prettify(source, lineStarts, doc.errors[0])}
	}
	if doc.contents == nil {
		return nil, nil
	}
	ctx := &jsCtx{doc: doc, anchors: map[*node]*anchorData{}}
	return ctx.toJS(doc.contents), nil
}

func linePos(lineStarts []int, offset int) (line, col int) {
	low, high := 0, len(lineStarts)
	for low < high {
		mid := (low + high) >> 1
		if lineStarts[mid] < offset {
			low = mid + 1
		} else {
			high = mid
		}
	}
	if low < len(lineStarts) && lineStarts[low] == offset {
		return low + 1, 1
	}
	if low == 0 {
		return 0, offset
	}
	return low, offset - lineStarts[low-1] + 1
}

func prettify(src []uint16, lineStarts []int, e parseError) string {
	msg := e.message
	line, col := linePos(lineStarts, e.pos[0])
	msg += " at line " + strconv.Itoa(line) + ", column " + strconv.Itoa(col)
	lineStart := func(i int) int {
		if i >= 0 && i < len(lineStarts) {
			return lineStarts[i]
		}
		return len(src)
	}
	ci := col - 1
	lineStr := substring(src, lineStart(line-1), lineStart(line))
	for len(lineStr) > 0 && (lineStr[len(lineStr)-1] == '\n' || lineStr[len(lineStr)-1] == '\r') {
		lineStr = lineStr[:len(lineStr)-1]
	}
	const ellipsis = 0x2026
	if ci >= 60 && len(lineStr) > 80 {
		trimStart := min(ci-39, len(lineStr)-79)
		lineStr = append([]uint16{ellipsis}, substring(lineStr, trimStart, len(lineStr))...)
		ci -= trimStart - 1
	}
	if len(lineStr) > 80 {
		lineStr = append(append([]uint16(nil), lineStr[:79]...), ellipsis)
	}
	onlySpaces := func(s []uint16) bool {
		for _, c := range s {
			if c != ' ' {
				return false
			}
		}
		return true
	}
	if line > 1 && onlySpaces(substring(lineStr, 0, ci)) {
		prev := substring(src, lineStart(line-2), lineStart(line-1))
		if len(prev) > 80 {
			prev = append(append([]uint16(nil), prev[:79]...), ellipsis, '\n')
		}
		lineStr = append(append([]uint16(nil), prev...), lineStr...)
	}
	if !onlySpaces(lineStr) {
		count := 1
		endLine, endCol := linePos(lineStarts, e.pos[1])
		if endLine == line && endCol > col {
			count = max(1, min(endCol-col, 80-ci))
		}
		msg += ":\n\n" + jsval.FromUTF16(lineStr) + "\n" + strings.Repeat(" ", max(ci, 0)) + strings.Repeat("^", count) + "\n"
	}
	return msg
}

type anchorData struct {
	aliasCount, count int
	res               any
	done              bool
}

type jsCtx struct {
	doc      *document
	anchors  map[*node]*anchorData
	onCreate func(any)
	// resolved maps each alias to the last node before it with its name.
	resolved map[*node]*node
	depth    int
}

const maxAliasCount = 100

func (c *jsCtx) toJS(n *node) any {
	if n == nil {
		return nil
	}
	c.depth++
	defer func() { c.depth-- }()
	if c.depth > maxDepth {
		throw("Maximum call stack size exceeded")
	}
	if !n.hasAnchor {
		return c.toJSON(n)
	}
	data := &anchorData{count: 1}
	c.anchors[n] = data
	c.onCreate = func(res any) {
		data.res, data.done = res, true
		c.onCreate = nil
	}
	res := c.toJSON(n)
	if c.onCreate != nil {
		c.onCreate(res)
	}
	return res
}

func (c *jsCtx) created(v any) {
	if c.onCreate != nil {
		c.onCreate(v)
	}
}

func (c *jsCtx) toJSON(n *node) any {
	switch n.kind {
	case kScalar:
		return n.value
	case kAlias:
		return c.alias(n)
	case kPair:
		o := jsval.NewObject()
		c.addPair(o, n)
		return o
	case kSeq:
		if n.class == "omap" {
			return c.omap(n)
		}
		seq := make([]any, len(n.items))
		var shared any = seq
		c.created(shared)
		for i, it := range n.items {
			seq[i] = c.toJS(it)
		}
		return shared
	}
	if n.class == "set" {
		s := &Set{}
		c.created(s)
		for _, p := range n.items {
			c.addToSet(s, p)
		}
		return s
	}
	o := jsval.NewObject()
	c.created(o)
	for _, p := range n.items {
		c.addPair(o, p)
	}
	return o
}

func (c *jsCtx) omap(n *node) any {
	m := &Map{}
	c.created(m)
	for _, p := range n.items {
		key := c.toJS(p.key)
		value := c.toJS(p.val)
		for _, k := range m.Keys {
			if sameValueZero(k, key) {
				throw("Ordered maps must not include duplicate keys")
			}
		}
		m.Keys = append(m.Keys, key)
		m.Values = append(m.Values, value)
	}
	return m
}

func sameValueZero(a, b any) bool {
	if x, ok := a.(float64); ok && math.IsNaN(x) {
		y, ok := b.(float64)
		return ok && math.IsNaN(y)
	}
	switch a.(type) {
	case []any:
		return false // arrays are compared by identity; no two keys share one
	}
	if _, ok := b.([]any); ok {
		return false
	}
	return a == b
}

func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return jsval.FormatNumber(x)
	case string:
		return x
	case *Symbol:
		return "Symbol(<<)"
	}
	return "[object Object]"
}

// stringKey is the property name a key gets in a plain object. Collection keys
// get a placeholder: the server never looks them up, and they cannot collide
// with a name it does look up.
func stringKey(key *node, jsKey any) string {
	switch x := jsKey.(type) {
	case nil:
		return ""
	case bool, float64, string:
		return scalarString(x)
	}
	return "[collection key " + strconv.Itoa(key.rng[0]) + "]"
}

func (c *jsCtx) isMergeKey(key *node) bool {
	return key.kind == kScalar && key.plain && key.value == "<<" && c.doc.version == "1.1"
}

func (c *jsCtx) addPair(o *jsval.Object, p *node) {
	switch {
	case p.key.merge || c.isMergeKey(p.key):
		c.merge(p.val, func(key, value any) {
			name := scalarString(key)
			if _, ok := o.Get(name); !ok {
				o.Set(name, value)
			}
		})
	default:
		jsKey := c.toJS(p.key)
		o.Set(stringKey(p.key, jsKey), c.toJS(p.val))
	}
}

func (c *jsCtx) addToSet(s *Set, p *node) {
	add := func(key, _ any) {
		for _, v := range s.Values {
			if sameValueZero(v, key) {
				return
			}
		}
		s.Values = append(s.Values, key)
	}
	if p.key.merge || c.isMergeKey(p.key) {
		c.merge(p.val, add)
		return
	}
	add(c.toJS(p.key), nil)
}

func (c *jsCtx) merge(value *node, add func(k, v any)) {
	c.depth++
	defer func() { c.depth-- }()
	if c.depth > maxDepth {
		throw("Maximum call stack size exceeded")
	}
	if value != nil && value.kind == kAlias {
		value = c.resolve(value)
	}
	if value != nil && value.kind == kSeq {
		for _, it := range value.items {
			c.mergeValue(it, add)
		}
		return
	}
	c.mergeValue(value, add)
}

func (c *jsCtx) mergeValue(value *node, add func(k, v any)) {
	if value != nil && value.kind == kAlias {
		value = c.resolve(value)
	}
	if value == nil || value.kind != kMap {
		throw("Merge sources must be maps or map aliases")
	}
	// The source is converted to a JavaScript Map, keeping raw keys.
	var keys, values []any
	set := func(k, v any) {
		keys = append(keys, k)
		values = append(values, v)
	}
	has := func(k any) bool {
		for _, x := range keys {
			if sameValueZero(x, k) {
				return true
			}
		}
		return false
	}
	c.created(nil)
	for _, p := range value.items {
		if p.key.merge || c.isMergeKey(p.key) {
			c.merge(p.val, func(k, v any) {
				if !has(k) {
					set(k, v)
				}
			})
			continue
		}
		k := c.toJS(p.key)
		v := c.toJS(p.val)
		if has(k) {
			for i, x := range keys {
				if sameValueZero(x, k) {
					values[i] = v
				}
			}
		} else {
			set(k, v)
		}
	}
	for i := range keys {
		add(keys[i], values[i])
	}
}

func (c *jsCtx) resolve(alias *node) *node {
	if c.resolved == nil {
		c.resolved = map[*node]*node{}
		last := map[string]*node{}
		var visit func(n *node)
		visit = func(n *node) {
			if n == nil {
				return
			}
			switch n.kind {
			case kAlias:
				c.resolved[n] = last[n.source]
			case kPair:
				visit(n.key)
				visit(n.val)
				return
			}
			if n.hasAnchor {
				last[n.anchor] = n
			}
			for _, it := range n.items {
				visit(it)
			}
		}
		visit(c.doc.contents)
	}
	return c.resolved[alias]
}

func (c *jsCtx) aliasCount(n *node) int {
	if n == nil {
		return 1
	}
	switch n.kind {
	case kAlias:
		if src := c.resolve(n); src != nil {
			if d := c.anchors[src]; d != nil {
				return d.count * d.aliasCount
			}
		}
		return 0
	case kMap, kSeq:
		count := 0
		for _, it := range n.items {
			count = max(count, c.aliasCount(it))
		}
		return count
	case kPair:
		return max(c.aliasCount(n.key), c.aliasCount(n.val))
	}
	return 1
}

func (c *jsCtx) alias(n *node) any {
	source := c.resolve(n)
	if source == nil {
		throw("Unresolved alias (the anchor must be set before the alias): " + n.source)
	}
	data := c.anchors[source]
	if data == nil {
		c.toJS(source)
		data = c.anchors[source]
	}
	if data == nil || !data.done {
		throw("This should not happen: Alias anchor was not resolved?")
	}
	data.count++
	if data.aliasCount == 0 {
		data.aliasCount = c.aliasCount(source)
	}
	if data.count*data.aliasCount > maxAliasCount {
		throw("Excessive alias count indicates a resource exhaustion attack")
	}
	return data.res
}
