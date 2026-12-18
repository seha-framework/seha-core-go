package matcho

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
)

var (
	formOpenRe = regexp.MustCompile(`<form\b[^>]*>`)
	modelAttr  = regexp.MustCompile(` model="([^"]*)"`)
	fieldRe    = regexp.MustCompile(`<field name="([a-z][a-z0-9_]*)">`)
	enumSafe   = regexp.MustCompile(`^[A-Za-z0-9 _.-]+$`)
)

// expandFields replaces the <field> tags of bound forms (<form model="m">)
// with ordinary matcho, before parsing. It returns the new source and the
// field names it bound, which the check accepts under form.
func expandFields(name, src string, models model.Set) (string, []string, error) {
	if !strings.Contains(src, "<field") && !modelAttr.MatchString(src) {
		return src, nil, nil
	}
	line := func(off int) int { return strings.Count(src[:off], "\n") + 1 }
	var b strings.Builder
	var names []string
	var bound *model.Model
	kind := ""
	i := 0
	for i < len(src) {
		rest := src[i:]
		next := strings.IndexByte(rest, '<')
		if next < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:next])
		i += next
		rest = src[i:]
		switch {
		case strings.HasPrefix(rest, "<form") && formOpenRe.MatchString(rest) && formOpenRe.FindStringIndex(rest)[0] == 0:
			tag := formOpenRe.FindString(rest)
			i += len(tag)
			if m := modelAttr.FindStringSubmatch(tag); m != nil {
				if bound != nil {
					return "", nil, i18n.Errorf("%s.matcho:%d: bound forms cannot be nested", name, line(i))
				}
				mname, k, _ := strings.Cut(m[1], ".")
				if k == "" {
					k = "create"
				}
				bound = models[mname]
				if bound == nil || (k != "create" && k != "update") {
					return "", nil, i18n.Errorf("%s.matcho:%d: unknown model %q", name, line(i), m[1])
				}
				kind = k
				tag = strings.Replace(tag, m[0], "", 1)
			}
			b.WriteString(tag)
		case strings.HasPrefix(rest, "</form>"):
			bound = nil
			b.WriteString("</form>")
			i += len("</form>")
		case strings.HasPrefix(rest, "<field"):
			m := fieldRe.FindStringSubmatch(rest)
			if m == nil || !strings.HasPrefix(rest, m[0]) {
				return "", nil, i18n.Errorf("%s.matcho:%d: <field name=\"...\"> expected", name, line(i))
			}
			if bound == nil {
				return "", nil, i18n.Errorf("%s.matcho:%d: <field> outside a form with model=\"...\"", name, line(i))
			}
			out, err := fieldHTML(bound, kind, m[1])
			if err != nil {
				return "", nil, fmt.Errorf("%s.matcho:%d: %w", name, line(i), err)
			}
			b.WriteString(out)
			names = append(names, m[1])
			i += len(m[0])
		default:
			b.WriteByte('<')
			i++
		}
	}
	return b.String(), names, nil
}

func attrText(s string) string {
	return strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;", "{", `\{`).Replace(s)
}

// fieldHTML is the one-line matcho that stands for <field name="f">.
func fieldHTML(m *model.Model, kind, name string) (string, error) {
	f := m.Field(name)
	if f == nil || f.Readonly {
		return "", i18n.Errorf("field %s is not an input of model %s", name, m.Name)
	}
	id := m.Name + "-" + name
	req := ""
	if kind == "create" && f.Required && f.Default == nil {
		req = " required"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<label for="%s">%s</label> `, id, name)
	switch f.Type {
	case "text":
		fmt.Fprintf(&b, `<textarea id="%s" name="%s"`, id, name)
		if f.MaxLength > 0 {
			fmt.Fprintf(&b, ` maxlength="%d"`, f.MaxLength)
		}
		fmt.Fprintf(&b, `%s>{ form.values.%s }</textarea>`, req, name)
	case "bool":
		input := fmt.Sprintf(`<input id="%s" type="checkbox" name="%s" value="true"`, id, name)
		fmt.Fprintf(&b, `<if form.values.%s == "true">%s checked><else>%s></if>`, name, input, input)
	case "enum":
		fmt.Fprintf(&b, `<select id="%s" name="%s"%s><option value="">-</option>`, id, name, req)
		for _, v := range f.Values {
			if !enumSafe.MatchString(v) {
				return "", i18n.Errorf("field %s: value %q cannot be written by <field>; write the select by hand", name, v)
			}
			fmt.Fprintf(&b, `<if form.values.%s == "%s"><option value="%s" selected>%s</option><else><option value="%s">%s</option></if>`, name, v, v, v, v, v)
		}
		b.WriteString(`</select>`)
	default:
		typ := "text"
		switch {
		case f.Secret:
			typ = "password"
		case f.Type == "int":
			typ = "number"
		}
		fmt.Fprintf(&b, `<input id="%s" type="%s" name="%s"`, id, typ, name)
		if f.Length > 0 {
			fmt.Fprintf(&b, ` maxlength="%d"`, f.Length)
		}
		if f.MinLength > 0 {
			fmt.Fprintf(&b, ` minlength="%d"`, f.MinLength)
		}
		if f.Pattern != "" {
			fmt.Fprintf(&b, ` pattern="%s"`, attrText(f.Pattern))
		}
		if f.Min != nil {
			b.WriteString(` min="` + strconv.FormatInt(*f.Min, 10) + `"`)
		}
		if f.Max != nil {
			b.WriteString(` max="` + strconv.FormatInt(*f.Max, 10) + `"`)
		}
		b.WriteString(req)
		if !f.Secret {
			fmt.Fprintf(&b, ` value="{ form.values.%s }"`, name)
		}
		b.WriteString(">")
	}
	fmt.Fprintf(&b, `<if form.errors.%s> <small>{ form.messages.%s }</small></if>`, name, name)
	return b.String(), nil
}
