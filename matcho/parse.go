package matcho

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/i18n"
)

const maxDepth = 32

var (
	identRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	segRe      = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*|[0-9]+)$`)
	viewNameRe = regexp.MustCompile(`^[a-z0-9_-]+(/[a-z0-9_-]+)*$`)
	zoneRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	intRe      = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,15})$`)
)

var urlAttrs = map[string]bool{"href": true, "src": true, "action": true, "formaction": true, "poster": true, "cite": true}

type kind int

const (
	kindPage kind = iota
	kindLayout
	kindPart
)

type node any

type text struct{ s string }

type value struct {
	path []string
	line int
}

// piece is a literal or a value inside a quoted attribute.
type piece struct {
	lit  string
	path []string
}

type attr struct {
	pieces []piece
	url    bool
	line   int
}

// tag is an HTML start tag with values in its attributes, or a post form.
type tag struct {
	parts []any // string or *attr
	csrf  bool
}

type cond struct {
	not  bool
	path []string
	op   string
	lit  any
	line int
}

type branch struct {
	cond *cond
	body []node
}

type ifNode struct {
	branches []*branch
	els      []node
	hasElse  bool
}

type each struct {
	name     string
	path     []string
	body     []node
	empty    []node
	hasEmpty bool
	line     int
}

type zone struct {
	name string // "" for the page content
	def  []node
}

type part struct {
	name string
	line int
}

type template struct {
	name    string
	kind    kind
	layout  string
	useLine int
	body    []node
	fills   map[string][]node
	zones   int
	// fields bound by <field> tags; the check accepts them under form
	fields []string
}

// partKey is the template a <part name="..."> refers to: a per-resource
// fragment (last segment starting with "_") or a file of parts/.
func partKey(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 && strings.HasPrefix(name[i+1:], "_") {
		return name
	}
	return "parts/" + name
}

func isFragment(name string) bool {
	i := strings.LastIndexByte(name, '/')
	return i >= 0 && strings.HasPrefix(name[i+1:], "_")
}

func (t *template) file() string { return t.name + ".matcho" }

type tokKind int

const (
	tText tokKind = iota
	tLit
	tValue
	tTag
	tCtl
)

type token struct {
	kind       tokKind
	start, end int
	s          string
	path       []string
	tag        *tag
	ctl        string
	arg        string
	each       [2]string
	cond       *cond
}

type parser struct {
	t    *template
	src  string
	toks []token
	// ranges removed from text by the line rules
	del [][2]int
	// spans of control tags, by line
	ctlSpans [][2]int
}

func (p *parser) line(off int) int { return strings.Count(p.src[:off], "\n") + 1 }

func (p *parser) errf(off int, format string, a ...any) error {
	return i18n.Errorf("%s:%d: "+format, append([]any{p.t.file(), p.line(off)}, a...)...)
}

func parsePath(s string) []string {
	parts := strings.Split(s, ".")
	if !identRe.MatchString(parts[0]) {
		return nil
	}
	for _, x := range parts[1:] {
		if !segRe.MatchString(x) {
			return nil
		}
	}
	return parts
}

func parse(name string, src string) (*template, error) {
	t := &template{name: name, fills: map[string][]node{}}
	switch {
	case strings.HasPrefix(name, "layouts/"):
		t.kind = kindLayout
	case strings.HasPrefix(name, "parts/"), isFragment(name):
		t.kind = kindPart
	}
	p := &parser{t: t, src: src}
	if err := p.scan(); err != nil {
		return nil, err
	}
	p.lineRules()
	if err := p.build(); err != nil {
		return nil, err
	}
	return t, nil
}

func (p *parser) scan() error {
	src := p.src
	n := len(src)
	textStart := 0
	flush := func(end int) {
		if end > textStart {
			p.toks = append(p.toks, token{kind: tText, start: textStart, end: end})
		}
	}
	i := 0
	for i < n {
		c := src[i]
		switch {
		case c == '\\' && i+1 < n && src[i+1] == '{':
			flush(i)
			p.toks = append(p.toks, token{kind: tLit, start: i, end: i + 2, s: "{"})
			i += 2
			textStart = i
		case c == '{':
			j := strings.IndexByte(src[i:], '}')
			nl := strings.IndexByte(src[i:], '\n')
			if j < 0 || (nl >= 0 && nl < j) {
				return p.errf(i, `unexpected "{" (write \{ for a literal brace)`)
			}
			inner := strings.TrimSpace(src[i+1 : i+j])
			path := parsePath(inner)
			if path == nil {
				return p.errf(i, "invalid path %q", inner)
			}
			flush(i)
			p.toks = append(p.toks, token{kind: tValue, start: i, end: i + j + 1, path: path})
			i += j + 1
			textStart = i
		case c == '<' && strings.HasPrefix(src[i:], "<!--"):
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				return p.errf(i, "unterminated HTML comment")
			}
			if k := strings.IndexByte(src[i:i+4+end], '{'); k >= 0 {
				return p.errf(i+k, `"{" is not allowed in an HTML comment`)
			}
			i += 4 + end + 3
		case c == '<' && (strings.HasPrefix(src[i:], "<{") || strings.HasPrefix(src[i:], "</{")):
			return p.errf(i, "a value is not allowed in a tag or attribute name")
		case c == '<':
			if ok, err := p.control(i, flush); err != nil {
				return err
			} else if ok > 0 {
				i = ok
				textStart = i
				continue
			}
			if i+1 < n && (src[i+1] == '!' || src[i+1] == '/') {
				end := strings.IndexByte(src[i:], '>')
				if end < 0 {
					return p.errf(i, "unterminated tag")
				}
				if k := strings.IndexByte(src[i:i+end], '{'); k >= 0 {
					return p.errf(i+k, "a value is not allowed in a tag or attribute name")
				}
				i += end + 1
				continue
			}
			if i+1 < n && isLetter(src[i+1]) {
				end, tg, err := p.startTag(i)
				if err != nil {
					return err
				}
				if tg != nil {
					flush(i)
					p.toks = append(p.toks, token{kind: tTag, start: i, end: end, tag: tg})
					textStart = end
				}
				i = end
				continue
			}
			i++
		default:
			i++
		}
	}
	flush(n)
	return nil
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' }

var controls = map[string]bool{
	"if": true, "elif": true, "else": true, "each": true, "empty": true,
	"use": true, "fill": true, "zone": true, "part": true,
	"/if": true, "/each": true, "/fill": true, "/zone": true,
}

var nameAttr = regexp.MustCompile(`^(layout|zone|name)="([^"]*)"$`)

// control reads a matcho tag at i; it returns the offset after it, or 0
// when the text at i is not a matcho tag.
func (p *parser) control(i int, flush func(int)) (int, error) {
	src := p.src
	j := i + 1
	if j < len(src) && src[j] == '/' {
		j++
	}
	for j < len(src) && src[j] >= 'a' && src[j] <= 'z' {
		j++
	}
	name := src[i+1 : j]
	if !controls[name] || j >= len(src) || (src[j] != ' ' && src[j] != '>') {
		return 0, nil
	}
	if name == "use" && !strings.HasPrefix(src[j:], " layout=") {
		return 0, nil
	}
	k := j
	quoted := false
	for k < len(src) && (quoted || src[k] != '>') {
		if src[k] == '"' {
			quoted = !quoted
		}
		if src[k] == '\n' {
			return 0, p.errf(i, "tags may not span lines")
		}
		k++
	}
	if k >= len(src) {
		return 0, p.errf(i, "unterminated tag")
	}
	inner := strings.TrimSpace(src[j:k])
	tok := token{kind: tCtl, start: i, end: k + 1, ctl: name}
	bad := func() (int, error) { return 0, p.errf(i, "invalid <%s> tag", name) }
	switch name {
	case "if", "elif":
		c := parseCond(inner)
		if c == nil {
			return 0, p.errf(i, "invalid condition %q", inner)
		}
		c.line = p.line(i)
		tok.cond = c
	case "each":
		f := strings.Fields(inner)
		if len(f) != 3 || f[1] != "in" || !identRe.MatchString(f[0]) || parsePath(f[2]) == nil {
			return bad()
		}
		tok.each = [2]string{f[0], f[2]}
	case "use", "fill", "part":
		m := nameAttr.FindStringSubmatch(inner)
		want := map[string]string{"use": "layout", "fill": "zone", "part": "name"}[name]
		if m == nil || m[1] != want {
			return bad()
		}
		if (name == "fill" && !zoneRe.MatchString(m[2])) || (name != "fill" && !viewNameRe.MatchString(m[2])) {
			return bad()
		}
		tok.arg = m[2]
	case "zone":
		if inner != "" {
			m := nameAttr.FindStringSubmatch(inner)
			if m == nil || m[1] != "name" || !zoneRe.MatchString(m[2]) {
				return bad()
			}
			tok.arg = m[2]
		}
	default:
		if inner != "" {
			return bad()
		}
	}
	flush(i)
	p.toks = append(p.toks, tok)
	p.ctlSpans = append(p.ctlSpans, [2]int{i, k + 1})
	return k + 1, nil
}

func parseCond(s string) *cond {
	c := &cond{}
	if rest, ok := strings.CutPrefix(s, "not "); ok {
		c.not = true
		s = strings.TrimSpace(rest)
	}
	left := s
	for _, op := range []string{"==", "!="} {
		if l, r, ok := strings.Cut(s, op); ok {
			if c.not {
				return nil
			}
			left = strings.TrimSpace(l)
			c.op = op
			lit, ok := parseLiteral(strings.TrimSpace(r))
			if !ok {
				return nil
			}
			c.lit = lit
			break
		}
	}
	c.path = parsePath(left)
	if c.path == nil {
		return nil
	}
	return c
}

func parseLiteral(s string) (any, bool) {
	switch {
	case s == "true":
		return true, true
	case s == "false":
		return false, true
	case s == "null":
		return nil, true
	case len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' && !strings.ContainsAny(s[1:len(s)-1], "\"\\"):
		return s[1 : len(s)-1], true
	case intRe.MatchString(s):
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	return nil, false
}

// startTag reads an HTML start tag at i. It returns a tag only when the tag
// holds values or is a post form; otherwise the tag stays plain text.
func (p *parser) startTag(i int) (int, *tag, error) {
	src := p.src
	j := i + 1
	for j < len(src) && (isLetter(src[j]) || (src[j] >= '0' && src[j] <= '9') || src[j] == '-' || src[j] == ':') {
		j++
	}
	name := strings.ToLower(src[i+1 : j])
	if j < len(src) && src[j] == '{' {
		return 0, nil, p.errf(j, "a value is not allowed in a tag or attribute name")
	}
	if name == "style" {
		return 0, nil, p.errf(i, "<style> is not allowed, use a file in public/")
	}
	tg := &tag{}
	dynamic := false
	litStart := i
	selfClosing := false
	for {
		for j < len(src) && isSpace(src[j]) {
			j++
		}
		if j >= len(src) {
			return 0, nil, p.errf(i, "unterminated tag")
		}
		if src[j] == '>' {
			j++
			break
		}
		if strings.HasPrefix(src[j:], "/>") {
			j += 2
			selfClosing = true
			break
		}
		as := j
		for j < len(src) && !isSpace(src[j]) && src[j] != '=' && src[j] != '>' && !strings.HasPrefix(src[j:], "/>") {
			if src[j] == '{' {
				return 0, nil, p.errf(j, "a value is not allowed in a tag or attribute name")
			}
			if src[j] == '"' || src[j] == '\'' || src[j] == '<' {
				return 0, nil, p.errf(j, "malformed tag")
			}
			j++
		}
		an := strings.ToLower(src[as:j])
		if an == "" {
			return 0, nil, p.errf(j, "malformed tag")
		}
		if strings.HasPrefix(an, "on") {
			return 0, nil, p.errf(as, "on* attributes are not allowed (%s)", an)
		}
		for j < len(src) && isSpace(src[j]) {
			j++
		}
		if j >= len(src) || src[j] != '=' {
			continue
		}
		j++
		for j < len(src) && isSpace(src[j]) {
			j++
		}
		if j >= len(src) {
			return 0, nil, p.errf(i, "unterminated tag")
		}
		var raw string
		if q := src[j]; q == '"' || q == '\'' {
			end := strings.IndexByte(src[j+1:], q)
			if end < 0 {
				return 0, nil, p.errf(i, "unterminated tag")
			}
			vs, ve := j+1, j+1+end
			raw = src[vs:ve]
			j = ve + 1
			pieces, err := p.attrPieces(vs, raw)
			if err != nil {
				return 0, nil, err
			}
			hasValue := false
			for _, pc := range pieces {
				if pc.path != nil {
					hasValue = true
				}
			}
			if hasValue {
				if an == "style" {
					return 0, nil, p.errf(vs, "a value is not allowed in the style attribute")
				}
				if name == "form" && (an == "action" || an == "method") {
					return 0, nil, p.errf(vs, "the form method and action must be written without values")
				}
				dynamic = true
				tg.parts = append(tg.parts, src[litStart:vs])
				tg.parts = append(tg.parts, &attr{pieces: pieces, url: urlAttrs[an] && pieces[0].path != nil, line: p.line(vs)})
				litStart = ve
			} else if len(pieces) == 1 && pieces[0].lit != raw {
				// an escaped brace: keep the unescaped text
				dynamic = true
				tg.parts = append(tg.parts, src[litStart:vs], pieces[0].lit)
				litStart = ve
			}
		} else {
			vs := j
			for j < len(src) && !isSpace(src[j]) && src[j] != '>' {
				j++
			}
			raw = src[vs:j]
			if strings.Contains(raw, "{") {
				return 0, nil, p.errf(vs, "a value is not allowed in an unquoted attribute")
			}
		}
		if name == "form" && an == "method" && strings.EqualFold(raw, "post") {
			tg.csrf = true
		}
		if name == "form" && an == "action" && (!strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, `/\`)) {
			return 0, nil, p.errf(i, "form action must be a local path starting with /")
		}
	}
	if name == "script" && !selfClosing {
		end := strings.Index(strings.ToLower(src[j:]), "</script")
		if end < 0 || strings.TrimSpace(src[j:j+end]) != "" {
			return 0, nil, p.errf(i, "inline <script> is not allowed, use <script src>")
		}
	}
	if !dynamic && !tg.csrf {
		return j, nil, nil
	}
	tg.parts = append(tg.parts, src[litStart:j])
	return j, tg, nil
}

// controlAt reports a matcho tag name at s[i] == '<'.
func controlAt(s string, i int) bool {
	j := i + 1
	if j < len(s) && s[j] == '/' {
		j++
	}
	for j < len(s) && s[j] >= 'a' && s[j] <= 'z' {
		j++
	}
	return controls[s[i+1:j]] && j < len(s) && (s[j] == ' ' || s[j] == '>') && !(s[i+1:j] == "use" && !strings.HasPrefix(s[j:], " layout="))
}

func (p *parser) attrPieces(off int, raw string) ([]piece, error) {
	for k := 0; k < len(raw); k++ {
		if raw[k] == '<' && controlAt(raw, k) {
			return nil, p.errf(off+k, "matcho tags are not allowed inside an HTML tag")
		}
	}
	var out []piece
	lit := strings.Builder{}
	for k := 0; k < len(raw); k++ {
		switch {
		case raw[k] == '\\' && k+1 < len(raw) && raw[k+1] == '{':
			lit.WriteByte('{')
			k++
		case raw[k] == '{':
			end := strings.IndexByte(raw[k:], '}')
			if end < 0 {
				return nil, p.errf(off+k, `unexpected "{" (write \{ for a literal brace)`)
			}
			inner := strings.TrimSpace(raw[k+1 : k+end])
			path := parsePath(inner)
			if path == nil {
				return nil, p.errf(off+k, "invalid path %q", inner)
			}
			if lit.Len() > 0 {
				out = append(out, piece{lit: lit.String()})
				lit.Reset()
			}
			out = append(out, piece{path: path})
			k += end
		default:
			lit.WriteByte(raw[k])
		}
	}
	if lit.Len() > 0 || len(out) == 0 {
		out = append(out, piece{lit: lit.String()})
	}
	return out, nil
}

// lineRules removes lines that hold only matcho tags, and the rest of the
// line around a <fill> block.
func (p *parser) lineRules() {
	src := p.src
	ls := 0
	span := 0
	for ls <= len(src) {
		le := strings.IndexByte(src[ls:], '\n')
		if le < 0 {
			le = len(src)
		} else {
			le += ls
		}
		has := false
		only := true
		pos := ls
		for span < len(p.ctlSpans) && p.ctlSpans[span][0] < le {
			s := p.ctlSpans[span]
			if strings.TrimLeft(src[pos:s[0]], " \t") != "" {
				only = false
			}
			has = true
			pos = s[1]
			span++
		}
		if strings.TrimLeft(src[pos:le], " \t") != "" {
			only = false
		}
		if has && only {
			end := le
			if end < len(src) {
				end++
			}
			p.del = append(p.del, [2]int{ls, end})
		}
		if le >= len(src) {
			break
		}
		ls = le + 1
	}
	for _, t := range p.toks {
		if t.kind != tCtl || (t.ctl != "fill" && t.ctl != "/fill") {
			continue
		}
		if t.ctl == "fill" {
			b := strings.LastIndexByte(src[:t.start], '\n') + 1
			if strings.Trim(src[b:t.start], " \t") == "" {
				p.del = append(p.del, [2]int{b, t.start})
			}
			continue
		}
		e := strings.IndexByte(src[t.end:], '\n')
		end := len(src)
		if e >= 0 {
			end = t.end + e + 1
		}
		if strings.Trim(src[t.end:end], " \t\n") == "" {
			p.del = append(p.del, [2]int{t.end, end})
		}
	}
}

func (p *parser) text(start, end int) string {
	var b strings.Builder
	pos := start
	for pos < end {
		next := end
		skip := -1
		for _, d := range p.del {
			if d[0] <= pos && pos < d[1] {
				skip = d[1]
				break
			}
			if d[0] > pos && d[0] < next {
				next = d[0]
			}
		}
		if skip >= 0 {
			pos = skip
			continue
		}
		b.WriteString(p.src[pos:next])
		pos = next
	}
	return b.String()
}

type frame struct {
	ctl  string
	ifn  *ifNode
	ea   *each
	zn   *zone
	fill string
	list *[]node
	off  int
}

func (p *parser) build() error {
	t := p.t
	stack := []*frame{{list: &t.body}}
	top := func() *frame { return stack[len(stack)-1] }
	seenContent := false
	push := func(f *frame) error {
		if len(stack) > maxDepth {
			return p.errf(f.off, "nesting deeper than 32 levels")
		}
		stack = append(stack, f)
		return nil
	}
	for _, tk := range p.toks {
		add := func(n node) { *top().list = append(*top().list, n) }
		switch tk.kind {
		case tText:
			s := p.text(tk.start, tk.end)
			if strings.TrimSpace(s) != "" {
				seenContent = true
			}
			if s != "" {
				add(&text{s})
			}
			continue
		case tLit:
			seenContent = true
			add(&text{tk.s})
			continue
		case tValue:
			seenContent = true
			add(&value{path: tk.path, line: p.line(tk.start)})
			continue
		case tTag:
			seenContent = true
			add(tk.tag)
			continue
		}
		f := top()
		unexpected := func() error { return p.errf(tk.start, "<%s> without its opening tag", strings.TrimPrefix(tk.ctl, "/")) }
		switch tk.ctl {
		case "use":
			if t.kind != kindPage {
				return p.errf(tk.start, "<use> is only allowed in a page")
			}
			if seenContent || t.layout != "" || len(stack) > 1 {
				return p.errf(tk.start, "<use> must be the first line of a page")
			}
			t.layout = tk.arg
			t.useLine = p.line(tk.start)
		case "if":
			n := &ifNode{branches: []*branch{{cond: tk.cond}}}
			add(n)
			if err := push(&frame{ctl: "if", ifn: n, list: &n.branches[0].body, off: tk.start}); err != nil {
				return err
			}
		case "elif":
			if f.ctl != "if" || f.ifn.hasElse {
				return unexpected()
			}
			b := &branch{cond: tk.cond}
			f.ifn.branches = append(f.ifn.branches, b)
			f.list = &b.body
		case "else":
			if f.ctl != "if" || f.ifn.hasElse {
				return unexpected()
			}
			f.ifn.hasElse = true
			f.list = &f.ifn.els
		case "/if":
			if f.ctl != "if" {
				return unexpected()
			}
			stack = stack[:len(stack)-1]
		case "each":
			e := &each{name: tk.each[0], path: parsePath(tk.each[1]), line: p.line(tk.start)}
			add(e)
			if err := push(&frame{ctl: "each", ea: e, list: &e.body, off: tk.start}); err != nil {
				return err
			}
		case "empty":
			if f.ctl != "each" || f.ea.hasEmpty {
				return unexpected()
			}
			f.ea.hasEmpty = true
			f.list = &f.ea.empty
		case "/each":
			if f.ctl != "each" {
				return unexpected()
			}
			stack = stack[:len(stack)-1]
		case "fill":
			if t.kind != kindPage || len(stack) > 1 {
				return p.errf(tk.start, "<fill> is only allowed at the top level of a page with a layout")
			}
			if _, dup := t.fills[tk.arg]; dup {
				return p.errf(tk.start, "zone %q filled twice", tk.arg)
			}
			body := []node{}
			t.fills[tk.arg] = body
			fr := &frame{ctl: "fill", fill: tk.arg, off: tk.start}
			fr.list = &body
			if err := push(fr); err != nil {
				return err
			}
		case "/fill":
			if f.ctl != "fill" {
				return unexpected()
			}
			t.fills[f.fill] = *f.list
			stack = stack[:len(stack)-1]
		case "zone":
			if t.kind != kindLayout {
				return p.errf(tk.start, "<zone> is only allowed in a layout")
			}
			z := &zone{name: tk.arg}
			add(z)
			if tk.arg == "" {
				t.zones++
				continue
			}
			if err := push(&frame{ctl: "zone", zn: z, list: &z.def, off: tk.start}); err != nil {
				return err
			}
		case "/zone":
			if f.ctl != "zone" {
				return unexpected()
			}
			stack = stack[:len(stack)-1]
		case "part":
			seenContent = true
			add(&part{name: tk.arg, line: p.line(tk.start)})
		}
	}
	if len(stack) > 1 {
		f := top()
		return p.errf(f.off, "<%s> is not closed", f.ctl)
	}
	if len(t.fills) > 0 && t.layout == "" {
		return i18n.Errorf("%s: <fill> needs <use layout> at the top of the page", t.file())
	}
	if t.kind == kindLayout && t.zones != 1 {
		return i18n.Errorf("%s: a layout needs exactly one <zone>", t.file())
	}
	return nil
}
