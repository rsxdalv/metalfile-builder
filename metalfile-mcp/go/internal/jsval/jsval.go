// Package jsval reproduces the parts of JavaScript values that are visible in the
// old server's output: JSON.parse, JSON.stringify, number formatting, object key
// order and UTF-16 string lengths.
//
// A value is nil, bool, float64, string, []any or *Object. Strings are WTF-8:
// UTF-8 that may also hold lone surrogates, as JavaScript strings can.
package jsval

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Object is a JavaScript plain object: integer keys iterate first in numeric
// order, then the other keys in insertion order.
type Object struct {
	keys    []string
	m       map[string]any
	indexes int // number of leading array-index keys
}

// NewObject builds an object from alternating keys and values.
func NewObject(pairs ...any) *Object {
	o := &Object{m: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func arrayIndex(k string) (uint64, bool) {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return 0, false
		}
	}
	n, _ := strconv.ParseUint(k, 10, 64)
	return n, n < math.MaxUint32
}

// Set adds or replaces a property. A replaced property keeps its position.
func (o *Object) Set(k string, v any) {
	if _, ok := o.m[k]; ok {
		o.m[k] = v
		return
	}
	o.m[k] = v
	n, isIndex := arrayIndex(k)
	if !isIndex {
		o.keys = append(o.keys, k)
		return
	}
	lo, hi := 0, o.indexes
	for lo < hi {
		mid := (lo + hi) / 2
		if x, _ := arrayIndex(o.keys[mid]); x < n {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	o.keys = append(o.keys, "")
	copy(o.keys[lo+1:], o.keys[lo:])
	o.keys[lo] = k
	o.indexes++
}

// Get returns a property and whether it exists.
func (o *Object) Get(k string) (any, bool) {
	v, ok := o.m[k]
	return v, ok
}

// Keys returns the property names in JavaScript iteration order.
func (o *Object) Keys() []string { return o.keys }

// Len is the number of properties.
func (o *Object) Len() int { return len(o.keys) }

// DecodeUTF8 decodes bytes as Node does: each maximal invalid subpart becomes
// one U+FFFD.
func DecodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.Write(b[i : i+size])
			i += size
			continue
		}
		sb.WriteRune(utf8.RuneError)
		c := b[i]
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c >= 0xE0 && c <= 0xEF:
			need = 2
			if c == 0xE0 {
				lo = 0xA0
			} else if c == 0xED {
				hi = 0x9F
			}
		case c >= 0xF0 && c <= 0xF4:
			need = 3
			if c == 0xF0 {
				lo = 0x90
			} else if c == 0xF4 {
				hi = 0x8F
			}
		}
		i++
		for k := 0; k < need && i < len(b) && b[i] >= lo && b[i] <= hi; k++ {
			i++
			lo, hi = 0x80, 0xBF
		}
	}
	return sb.String()
}

// ToUTF16 converts a WTF-8 string to UTF-16 code units.
func ToUTF16(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		if c, ok := surrogateAt(s, i); ok {
			out = append(out, c)
			i += 3
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r >= 0x10000 {
			a, b := utf16.EncodeRune(r)
			out = append(out, uint16(a), uint16(b))
		} else {
			out = append(out, uint16(r))
		}
		i += size
	}
	return out
}

func surrogateAt(s string, i int) (uint16, bool) {
	if i+2 < len(s) && s[i] == 0xED && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2]&0xC0 == 0x80 {
		return 0xD000 | uint16(s[i+1]&0x3F)<<6 | uint16(s[i+2]&0x3F), true
	}
	return 0, false
}

// FromUTF16 converts UTF-16 code units to WTF-8.
func FromUTF16(u []uint16) string {
	var sb strings.Builder
	sb.Grow(len(u))
	for i := 0; i < len(u); i++ {
		c := rune(u[i])
		if c >= 0xD800 && c <= 0xDFFF {
			if c < 0xDC00 && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF {
				sb.WriteRune(utf16.DecodeRune(c, rune(u[i+1])))
				i++
				continue
			}
			sb.Write([]byte{0xED, 0x80 | byte(c>>6)&0x3F, 0x80 | byte(c)&0x3F})
			continue
		}
		sb.WriteRune(c)
	}
	return sb.String()
}

// Len16 is the JavaScript length of a string.
func Len16(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c&0xC0 != 0x80 {
			n++
			if c >= 0xF0 {
				n++
			}
		}
	}
	return n
}

// WellFormed replaces lone surrogates with U+FFFD, as happens when JavaScript
// encodes a string as UTF-8.
func WellFormed(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string(utf16.Decode(ToUTF16(s)))
}

// FormatNumber is Number.prototype.toString for a float64.
func FormatNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	if a := math.Abs(f); a >= 1e-6 && a < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	i := strings.IndexByte(s, 'e')
	exp, _ := strconv.Atoi(s[i+1:])
	if exp > 0 {
		return s[:i] + "e+" + strconv.Itoa(exp)
	}
	return s[:i] + "e" + strconv.Itoa(exp)
}

const hexDigits = "0123456789abcdef"

// Quote is JSON.stringify for a string.
func Quote(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) + 2)
	sb.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if c, ok := surrogateAt(s, i); ok {
			sb.WriteString(`\u`)
			for shift := 12; shift >= 0; shift -= 4 {
				sb.WriteByte(hexDigits[c>>shift&0xF])
			}
			i += 2
			continue
		}
		switch c := s[i]; c {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			if c < 0x20 {
				sb.WriteString(`\u00`)
				sb.WriteByte(hexDigits[c>>4])
				sb.WriteByte(hexDigits[c&0xF])
			} else {
				sb.WriteByte(c)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// Stringify is JSON.stringify(v, null, indent).
func Stringify(v any, indent string) string {
	var sb strings.Builder
	write(&sb, v, indent, "")
	return sb.String()
}

func write(sb *strings.Builder, v any, indent, cur string) {
	switch x := v.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		sb.WriteString(strconv.FormatBool(x))
	case int:
		sb.WriteString(strconv.Itoa(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			sb.WriteString("null")
		} else {
			sb.WriteString(FormatNumber(x))
		}
	case string:
		sb.WriteString(Quote(x))
	case []any:
		writeList(sb, '[', ']', len(x), indent, cur, func(i int, inner string) {
			write(sb, x[i], indent, inner)
		})
	case *Object:
		writeList(sb, '{', '}', x.Len(), indent, cur, func(i int, inner string) {
			k := x.keys[i]
			sb.WriteString(Quote(k))
			sb.WriteByte(':')
			if indent != "" {
				sb.WriteByte(' ')
			}
			write(sb, x.m[k], indent, inner)
		})
	default:
		panic("jsval: unsupported value")
	}
}

func writeList(sb *strings.Builder, open, end byte, n int, indent, cur string, item func(int, string)) {
	sb.WriteByte(open)
	inner := cur + indent
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		if indent != "" {
			sb.WriteByte('\n')
			sb.WriteString(inner)
		}
		item(i, inner)
	}
	if indent != "" && n > 0 {
		sb.WriteByte('\n')
		sb.WriteString(cur)
	}
	sb.WriteByte(end)
}

// maxDepth bounds recursion on hostile input.
const maxDepth = 100000

var errSyntax = errors.New("invalid JSON")

type parser struct {
	s     string
	i     int
	depth int
}

// Parse is JSON.parse.
func Parse(s string) (any, error) {
	p := &parser{s: s}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i != len(p.s) {
		return nil, errSyntax
	}
	return v, nil
}

func (p *parser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *parser) eat(c byte) bool {
	p.space()
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

func (p *parser) value() (any, error) {
	p.space()
	if p.i >= len(p.s) {
		return nil, errSyntax
	}
	switch c := p.s[p.i]; {
	case c == '"':
		return p.str()
	case c == '{' || c == '[':
		p.i++
		p.depth++
		defer func() { p.depth-- }()
		if p.depth > maxDepth {
			return nil, errSyntax
		}
		if c == '{' {
			return p.object()
		}
		return p.array()
	case c == '-' || (c >= '0' && c <= '9'):
		return p.number()
	}
	for _, lit := range []struct {
		word string
		v    any
	}{{"true", true}, {"false", false}, {"null", nil}} {
		if strings.HasPrefix(p.s[p.i:], lit.word) {
			p.i += len(lit.word)
			return lit.v, nil
		}
	}
	return nil, errSyntax
}

func (p *parser) object() (any, error) {
	o := NewObject()
	if p.eat('}') {
		return o, nil
	}
	for {
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			return nil, errSyntax
		}
		k, err := p.str()
		if err != nil || !p.eat(':') {
			return nil, errSyntax
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		o.Set(k, v)
		if p.eat('}') {
			return o, nil
		}
		if !p.eat(',') {
			return nil, errSyntax
		}
	}
}

func (p *parser) array() (any, error) {
	a := []any{}
	if p.eat(']') {
		return a, nil
	}
	for {
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		a = append(a, v)
		if p.eat(']') {
			return a, nil
		}
		if !p.eat(',') {
			return nil, errSyntax
		}
	}
}

func (p *parser) digits() int {
	n := 0
	for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		p.i++
		n++
	}
	return n
}

func (p *parser) number() (any, error) {
	start := p.i
	if p.s[p.i] == '-' {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] == '0' {
		p.i++
	} else if p.digits() == 0 {
		return nil, errSyntax
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		if p.digits() == 0 {
			return nil, errSyntax
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		if p.digits() == 0 {
			return nil, errSyntax
		}
	}
	f, _ := strconv.ParseFloat(p.s[start:p.i], 64) // out of range gives ±Inf, as in JavaScript
	return f, nil
}

func (p *parser) hex4() (uint16, bool) {
	if p.i+4 > len(p.s) {
		return 0, false
	}
	n, err := strconv.ParseUint(p.s[p.i:p.i+4], 16, 16)
	if err != nil {
		return 0, false
	}
	p.i += 4
	return uint16(n), true
}

func (p *parser) str() (string, error) {
	p.i++
	var sb strings.Builder
	var pending []uint16 // \u escapes, so surrogate pairs combine
	flush := func() {
		if len(pending) > 0 {
			sb.WriteString(FromUTF16(pending))
			pending = pending[:0]
		}
	}
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		switch {
		case c == '"':
			flush()
			return sb.String(), nil
		case c < 0x20:
			return "", errSyntax
		case c != '\\':
			flush()
			sb.WriteByte(c)
			continue
		}
		if p.i >= len(p.s) {
			return "", errSyntax
		}
		e := p.s[p.i]
		p.i++
		if e == 'u' {
			u, ok := p.hex4()
			if !ok {
				return "", errSyntax
			}
			pending = append(pending, u)
			continue
		}
		flush()
		k := strings.IndexByte(`"\/bfnrt`, e)
		if k < 0 {
			return "", errSyntax
		}
		sb.WriteByte("\"\\/\b\f\n\r\t"[k])
	}
	return "", errSyntax
}
