package i18n

import (
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
)

// A message is parsed once, when the catalog is loaded. The syntax is the ICU MessageFormat
// subset next-intl uses in the frontends:
//
//	Hello, {name}!
//	{count, plural, =0 {No files} one {# file} few {# files} many {# files} other {# files}}
//	{role, select, admin {Administrator} other {User}}
//
// ” is an apostrophe; an apostrophe before { } (or # inside a plural) quotes up to the next one.
type message []node

type node interface {
	format(b *strings.Builder, f *formatter)
}

type formatter struct {
	lang   string
	args   map[string]any
	num    any // the value # stands for (the innermost plural)
	escape func(string) string
}

type textNode string

func (n textNode) format(b *strings.Builder, _ *formatter) { b.WriteString(string(n)) }

type argNode string

func (n argNode) format(b *strings.Builder, f *formatter) {
	v, ok := f.args[string(n)]
	if !ok {
		b.WriteString("{" + string(n) + "}")
		return
	}
	b.WriteString(f.escape(fmt.Sprint(v)))
}

type poundNode struct{}

func (poundNode) format(b *strings.Builder, f *formatter) {
	if f.num == nil {
		b.WriteByte('#')
		return
	}
	b.WriteString(f.escape(fmt.Sprint(f.num)))
}

type choiceNode struct {
	arg    string
	plural bool
	cases  map[string]message // "one", "few", "=0", "admin", "other"…
}

func (n *choiceNode) format(b *strings.Builder, f *formatter) {
	v, ok := f.args[n.arg]
	var m message
	if n.plural {
		x, isNum := toFloat(v)
		if isNum {
			m = n.cases["="+strconv.FormatFloat(x, 'f', -1, 64)]
			if m == nil {
				m = n.cases[pluralCategory(f.lang, x)]
			}
		}
		if m == nil {
			m = n.cases["other"]
		}
		inner := *f
		if ok {
			inner.num = v
		}
		m.write(b, &inner)
		return
	}
	if ok {
		m = n.cases[fmt.Sprint(v)]
	}
	if m == nil {
		m = n.cases["other"]
	}
	m.write(b, f)
}

func (m message) write(b *strings.Builder, f *formatter) {
	for _, n := range m {
		n.format(b, f)
	}
}

func (m message) render(lang string, args map[string]any, html bool) string {
	f := &formatter{lang: lang, args: args, escape: func(s string) string { return s }}
	if html {
		f.escape = template.HTMLEscapeString
	}
	var b strings.Builder
	m.write(&b, f)
	return b.String()
}

// argNames lists the arguments a message uses (for Bundle.Check).
func (m message) argNames(into map[string]bool) {
	for _, n := range m {
		switch n := n.(type) {
		case argNode:
			into[string(n)] = true
		case *choiceNode:
			into[n.arg] = true
			for _, c := range n.cases {
				c.argNames(into)
			}
		}
	}
}

// plurals lists the plural nodes of a message (for Bundle.Check).
func (m message) plurals(into *[]*choiceNode) {
	for _, n := range m {
		if c, ok := n.(*choiceNode); ok {
			if c.plural {
				*into = append(*into, c)
			}
			for _, sub := range c.cases {
				sub.plurals(into)
			}
		}
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	}
	return 0, false
}

// ---- parser ----

type parser struct {
	src []rune
	pos int
}

func parseMessage(s string) (message, error) {
	p := &parser{src: []rune(s)}
	m, err := p.message(false)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected %q at %d", p.src[p.pos], p.pos)
	}
	return m, nil
}

// message reads up to an unmatched } (left for the caller) or the end.
func (p *parser) message(inPlural bool) (message, error) {
	var m message
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			m = append(m, textNode(text.String()))
			text.Reset()
		}
	}
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '\'':
			p.pos++
			if p.pos < len(p.src) && p.src[p.pos] == '\'' {
				text.WriteRune('\'')
				p.pos++
				continue
			}
			if p.pos < len(p.src) && (p.src[p.pos] == '{' || p.src[p.pos] == '}' || (inPlural && p.src[p.pos] == '#')) {
				for {
					if p.pos >= len(p.src) {
						return nil, fmt.Errorf("unterminated quote")
					}
					q := p.src[p.pos]
					p.pos++
					if q == '\'' {
						if p.pos < len(p.src) && p.src[p.pos] == '\'' {
							text.WriteRune('\'')
							p.pos++
							continue
						}
						break
					}
					text.WriteRune(q)
				}
				continue
			}
			text.WriteRune('\'')
		case c == '#' && inPlural:
			flush()
			m = append(m, poundNode{})
			p.pos++
		case c == '{':
			flush()
			p.pos++
			n, err := p.argument(inPlural)
			if err != nil {
				return nil, err
			}
			m = append(m, n)
		case c == '}':
			flush()
			return m, nil
		default:
			text.WriteRune(c)
			p.pos++
		}
	}
	flush()
	return m, nil
}

func (p *parser) spaces() {
	for p.pos < len(p.src) && strings.ContainsRune(" \t\r\n", p.src[p.pos]) {
		p.pos++
	}
}

func (p *parser) word() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || c == '-' || c == '.' || c == '=' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			p.pos++
			continue
		}
		break
	}
	return string(p.src[start:p.pos])
}

func (p *parser) expect(c rune) error {
	p.spaces()
	if p.pos >= len(p.src) {
		return fmt.Errorf("expected %q, got the end", c)
	}
	if p.src[p.pos] != c {
		return fmt.Errorf("expected %q at %d, got %q", c, p.pos, p.src[p.pos])
	}
	p.pos++
	return nil
}

// argument reads what follows {: "name}", "name, plural, …}" or "name, select, …}".
func (p *parser) argument(inPlural bool) (node, error) {
	p.spaces()
	name := p.word()
	if name == "" || strings.HasPrefix(name, "=") {
		return nil, fmt.Errorf("bad argument name at %d", p.pos)
	}
	p.spaces()
	if p.pos < len(p.src) && p.src[p.pos] == '}' {
		p.pos++
		return argNode(name), nil
	}
	if err := p.expect(','); err != nil {
		return nil, err
	}
	p.spaces()
	kind := p.word()
	if kind != "plural" && kind != "select" {
		return nil, fmt.Errorf("argument %q: unsupported type %q (plural or select)", name, kind)
	}
	if err := p.expect(','); err != nil {
		return nil, err
	}
	n := &choiceNode{arg: name, plural: kind == "plural", cases: map[string]message{}}
	for {
		p.spaces()
		if p.pos >= len(p.src) {
			return nil, fmt.Errorf("argument %q: unterminated", name)
		}
		if p.src[p.pos] == '}' {
			p.pos++
			break
		}
		sel := p.word()
		if sel == "" {
			return nil, fmt.Errorf("argument %q: expected a selector at %d", name, p.pos)
		}
		if n.plural && strings.HasPrefix(sel, "=") {
			x, err := strconv.ParseFloat(sel[1:], 64)
			if err != nil {
				return nil, fmt.Errorf("argument %q: bad selector %q", name, sel)
			}
			sel = "=" + strconv.FormatFloat(x, 'f', -1, 64)
		} else if n.plural && !validCategory[sel] {
			return nil, fmt.Errorf("argument %q: unknown plural category %q", name, sel)
		}
		if _, dup := n.cases[sel]; dup {
			return nil, fmt.Errorf("argument %q: duplicate selector %q", name, sel)
		}
		if err := p.expect('{'); err != nil {
			return nil, err
		}
		sub, err := p.message(n.plural || inPlural)
		if err != nil {
			return nil, err
		}
		if err := p.expect('}'); err != nil {
			return nil, err
		}
		n.cases[sel] = sub
	}
	if _, ok := n.cases["other"]; !ok {
		return nil, fmt.Errorf("argument %q: no \"other\" case", name)
	}
	return n, nil
}
