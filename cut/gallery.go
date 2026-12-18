package cut

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/project"
)

// Gallery adds the administration pages of a model: a page resource under
// /gallery/<model>s, reserved to the gallery_<model>:read and :write scopes,
// with views that use the gallery layout.
func Gallery(root, modelName string) ([]string, error) {
	m, err := project.Load(root)
	if err != nil {
		return nil, err
	}
	if m.UI.Kind != "matcho" {
		return nil, i18n.New("the gallery needs matcho views (ui = \"matcho\" in seha.toml)")
	}
	c, err := contract.Load(root)
	if err != nil {
		return nil, i18n.Errorf("contract must load before cutting: %w", err)
	}
	mo := c.Models[modelName]
	if mo == nil {
		return nil, i18n.Errorf("unknown model %q (lode cut model %s ...)", modelName, modelName)
	}
	if mo.Unit != "" {
		return nil, i18n.Errorf("model %s is served by unit %s: not supported by the gallery yet", modelName, mo.Unit)
	}
	actions := []string{"index", "show", "create", "update", "delete"}
	if writeNeedsCode(mo) {
		actions = []string{"index", "show", "delete"}
	}
	read, write := []string{"gallery_" + modelName + ":read"}, []string{"gallery_" + modelName + ":write"}
	spec := ControllerSpec{
		Name:    "gallery_" + modelName + "s",
		Model:   modelName,
		Path:    "/gallery/" + strings.ReplaceAll(modelName, "_", "-") + "s",
		Page:    true,
		Access:  contract.AccessSession,
		Actions: actions,
		Scopes:  map[string][]string{"index": read, "show": read, "create": write, "update": write, "delete": write},
		View:    galleryView,
	}
	files, err := Controller(root, spec)
	if err != nil {
		return nil, err
	}
	more, err := galleryAccess(root)
	files = append(files, more...)
	if err != nil {
		return files, err
	}
	for rel, body := range map[string]string{"app/views/layouts/gallery.matcho": galleryLayout, "public/gallery.css": galleryCSS} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return files, err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return files, err
		}
		files = append(files, rel)
	}
	return files, nil
}

// galleryAccess adds, once, the sign-in, sign-out and home pages of the
// gallery, then rewrites the home view with a link per gallery resource.
func galleryAccess(root string) ([]string, error) {
	c, err := contract.Load(root)
	if err != nil {
		return nil, err
	}
	var files []string
	if c.ByID("gallery.sign_in") == nil {
		reason := "Sign-in page of the administration panel."
		pages := []Spec{
			{ID: "gallery.sign_in", Path: "/gallery/sign-in", Access: contract.AccessPublic, Reason: reason},
			{ID: "gallery.sign_in_send", Method: "post", Path: "/gallery/sign-in", Access: contract.AccessPublic, Reason: reason,
				Rate: "10/min/ip", View: "gallery/sign_in", Redirect: "/gallery"},
			{ID: "gallery.home", Path: "/gallery", Access: contract.AccessSession},
			{ID: "gallery.sign_out", Method: "post", Path: "/gallery/sign-out", Access: contract.AccessSession,
				View: "gallery/home", Redirect: "/gallery/sign-in"},
		}
		for _, p := range pages {
			f, err := Page(root, p)
			files = append(files, f...)
			if err != nil {
				return files, err
			}
		}
		for rel, body := range map[string]string{
			"contract/schemas/gallery.sign_in_send.in.json": signInSchema,
			"app/views/gallery/sign_in.matcho":              signInView,
			"app/handlers/gallery_sign_in_send.go":          signInHandler,
			"app/handlers/gallery_sign_out.go":              signOutHandler,
		} {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if rel[len(rel)-3:] == ".go" {
				if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
					continue
				}
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return files, err
			}
		}
		if c, err = contract.Load(root); err != nil {
			return files, err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<use layout=\"gallery\">\n<fill zone=\"title\">gallery</fill>\n<h1>gallery</h1>\n<ul class=\"models\">\n")
	for _, rs := range c.Resources {
		if strings.HasPrefix(rs.Name, "gallery_") {
			fmt.Fprintf(&b, "  <li><a href=\"/gallery/%ss\">%s</a></li>\n", strings.ReplaceAll(rs.Model, "_", "-"), rs.Model)
		}
	}
	fmt.Fprintf(&b, "</ul>\n<form method=\"post\">\n  <button formaction=\"/gallery/sign-out\">%s</button>\n</form>\n", i18n.T("Sign out"))
	if err := os.WriteFile(filepath.Join(root, "app", "views", "gallery", "home.matcho"), []byte(b.String()), 0o644); err != nil {
		return files, err
	}
	return files, nil
}

const signInSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "gallery.sign_in_send.in",
  "type": "object",
  "additionalProperties": false,
  "required": ["email", "password"],
  "properties": {
    "email": { "type": "string", "minLength": 3, "maxLength": 254 },
    "password": { "type": "string", "minLength": 1, "maxLength": 1024 }
  }
}
`

const signInView = `<use layout="gallery">
<fill zone="title">sign in</fill>
<h1>gallery</h1>
<form method="post" class="grid">
  <p><label>email <input type="email" name="email" value="{ form.values.email }" required></label></p>
  <p><label>password <input type="password" name="password" required></label></p>
  <if form.errors.password><p class="error">{ form.messages.password }</p></if>
  <p><button class="primary">OK</button></p>
</form>
`

const signInHandler = `package handlers

import "github.com/seha-framework/seha-core-go/kernel"

// GallerySignInSend opens a page session for the administration panel.
func GallerySignInSend(c *kernel.Call) (any, error) {
	var in struct {
		Email    string ` + "`json:\"email\"`" + `
		Password string ` + "`json:\"password\"`" + `
	}
	if err := c.Bind(&in); err != nil {
		return nil, err
	}
	return map[string]any{}, c.SignIn(in.Email, in.Password)
}
`

const signOutHandler = `package handlers

import "github.com/seha-framework/seha-core-go/kernel"

// GallerySignOut closes the page session.
func GallerySignOut(c *kernel.Call) (any, error) {
	return map[string]any{}, c.SignOut()
}
`

// galleryFields writes one labelled control per writable field, typed after
// the model.
func galleryFields(b *strings.Builder, mo *model.Model, from int) {
	for _, f := range mo.Fields {
		if f.Readonly {
			continue
		}
		val, is := "", func(v string) string { return "" }
		switch from {
		case formValues:
			val = "{ form.values." + f.Name + " }"
			is = func(v string) string { return "form.values." + f.Name + " == \"" + v + "\"" }
		case rowValues:
			val = "{ " + f.Name + " }"
			is = func(v string) string {
				if f.Type == "bool" {
					return f.Name + " == " + v
				}
				return f.Name + " == \"" + v + "\""
			}
		}
		req := ""
		if f.Required {
			req = " required"
		}
		fmt.Fprintf(b, "  <p><label>%s ", f.Name)
		switch {
		case f.Secret:
			fmt.Fprintf(b, "<input type=\"password\" name=%q%s>", f.Name, req)
		case f.Type == "text":
			fmt.Fprintf(b, "<textarea name=%q rows=\"6\"%s>%s</textarea>", f.Name, req, val)
		case f.Type == "bool" || f.Type == "enum":
			opts := f.Values
			if f.Type == "bool" {
				opts = []string{"false", "true"}
			}
			fmt.Fprintf(b, "<select name=%q%s>", f.Name, req)
			if f.Type == "enum" {
				b.WriteString("<option value=\"\">-</option>")
			}
			for _, o := range opts {
				if from == emptyForm {
					fmt.Fprintf(b, "<option value=%q>%s</option>", o, o)
					continue
				}
				fmt.Fprintf(b, "<if %s><option value=%q selected>%s</option><else><option value=%q>%s</option></if>", is(o), o, o, o, o)
			}
			b.WriteString("</select>")
		default:
			typ := "text"
			if f.Type == "int" {
				typ = "number"
			}
			if val != "" {
				val = " value=\"" + val + "\""
			}
			fmt.Fprintf(b, "<input type=%q name=%q%s%s>", typ, f.Name, req, val)
		}
		b.WriteString("</label></p>\n")
		if from == formValues {
			fmt.Fprintf(b, "  <if form.errors.%s><p class=\"error\">{ form.messages.%s }</p></if>\n", f.Name, f.Name)
		}
	}
}

// writeNeedsCode mirrors the default-action refusals: a secret field must be
// transformed, a required readonly field without default comes from code.
func writeNeedsCode(mo *model.Model) bool {
	for _, f := range mo.Fields {
		if f.Secret || (f.Readonly && f.Required && f.Default == nil) {
			return true
		}
	}
	return false
}

// listed returns the fields shown in the list: at most five, never secret.
func listed(mo *model.Model) []model.Field {
	var out []model.Field
	for _, f := range mo.Fields {
		if !f.Secret && f.Type != "text" && len(out) < 5 {
			out = append(out, f)
		}
	}
	return out
}

func galleryView(s ControllerSpec, mo *model.Model, action string, want map[string]bool) string {
	var b strings.Builder
	t := i18n.T
	fmt.Fprintf(&b, "<use layout=\"gallery\">\n<fill zone=\"title\">%s</fill>\n", mo.Name)
	fmt.Fprintf(&b, "<nav class=\"crumbs\"><a href=\"%s\">%s</a></nav>\n", s.Path, mo.Name)
	switch action {
	case "index":
		fmt.Fprintf(&b, "<h1>%s</h1>\n", mo.Name)
		if want["create"] {
			fmt.Fprintf(&b, "<details class=\"new\">\n<summary>%s</summary>\n<form method=\"post\" class=\"grid\">\n", t("New"))
			galleryFields(&b, mo, emptyForm)
			fmt.Fprintf(&b, "  <p><button class=\"primary\">%s</button></p>\n</form>\n</details>\n", t("Create"))
		}
		b.WriteString("<table>\n<thead><tr><th>id</th>")
		for _, f := range listed(mo) {
			fmt.Fprintf(&b, "<th>%s</th>", f.Name)
		}
		fmt.Fprintf(&b, "</tr></thead>\n<tbody>\n<each item in items>\n<tr><td class=\"mono\"><a href=\"%s/{ item.id }\">{ item.id }</a></td>", s.Path)
		for _, f := range listed(mo) {
			fmt.Fprintf(&b, "<td>{ item.%s }</td>", f.Name)
		}
		fmt.Fprintf(&b, "</tr>\n<empty>\n<tr><td colspan=\"%d\" class=\"mute\">%s</td></tr>\n</each>\n</tbody>\n</table>\n", len(listed(mo))+1, t("No rows."))
	case "show":
		b.WriteString("<h1 class=\"mono\">{ id }</h1>\n<dl>\n")
		for _, f := range mo.Fields {
			if !f.Secret {
				fmt.Fprintf(&b, "  <dt>%s</dt><dd>{ %s }</dd>\n", f.Name, f.Name)
			}
		}
		b.WriteString("</dl>\n")
		if want["update"] {
			fmt.Fprintf(&b, "<h2>%s</h2>\n<form method=\"post\" class=\"grid\">\n", t("Edit"))
			galleryFields(&b, mo, rowValues)
			fmt.Fprintf(&b, "  <p><button class=\"primary\">%s</button></p>\n</form>\n", t("Save"))
		}
		if want["delete"] {
			fmt.Fprintf(&b, "<details class=\"danger\">\n<summary>%s</summary>\n<form method=\"post\">\n  <p>%s</p>\n  <button formaction=\"%s/{ id }/delete\">%s</button>\n</form>\n</details>\n",
				t("Delete"), t("Delete this row? This cannot be undone."), s.Path, t("Delete"))
		}
	case "create", "update":
		fmt.Fprintf(&b, "<h1>%s</h1>\n<p class=\"error\">%s</p>\n<form method=\"post\" class=\"grid\">\n", mo.Name, t("Some fields are invalid."))
		galleryFields(&b, mo, formValues)
		fmt.Fprintf(&b, "  <p><button class=\"primary\">%s</button></p>\n</form>\n", t("Save"))
	case "delete":
		fmt.Fprintf(&b, "<h1>%s</h1>\n<p class=\"error\">%s</p>\n", mo.Name, t("Not deleted."))
	}
	return b.String()
}

const galleryLayout = `<!doctype html>
<html>
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title><zone name="title">gallery</zone> · gallery</title>
  <link rel="stylesheet" href="/assets/gallery.css">
</head>
<body>
  <header><a href="/" class="brand">gallery</a><span><if user>{ user.id }</if></span></header>
  <main>
    <zone>
  </main>
</body>
</html>
`

const galleryCSS = `:root{--bg:#0F1115;--sf:#161920;--rs:#1D2129;--ln:#2A2F38;--ink:#E6E8EB;--mute:#9AA1AC;--ok:#10B981;--info:#2563EB;--fault:#DC2626;color-scheme:dark}
@media (prefers-color-scheme:light){:root{--bg:#F8F9FA;--sf:#FFFFFF;--rs:#F1F3F5;--ln:#D9DDE3;--ink:#111318;--mute:#4B5260;color-scheme:light}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:14px/1.5 Inter,system-ui,sans-serif}
a{color:var(--info);text-decoration:none}a:hover{text-decoration:underline}:focus-visible{outline:2px solid var(--info);outline-offset:2px}
header{display:flex;justify-content:space-between;padding:12px 24px;border-bottom:1px solid var(--ln);background:var(--sf)}
.brand{color:var(--ink);font-weight:600}header span{color:var(--mute);font-family:ui-monospace,monospace;font-size:13px}
main{max-width:1100px;margin:0 auto;padding:24px}h1{font-size:20px;font-weight:600;margin:8px 0 16px}h2{font-size:16px;font-weight:600;margin:24px 0 8px}
.crumbs{font-size:13px}.mono{font-family:ui-monospace,monospace;font-size:13px}.mute{color:var(--mute)}
table{border-collapse:collapse;width:100%;font-variant-numeric:tabular-nums;border:1px solid var(--ln)}
th,td{border-bottom:1px solid var(--ln);padding:6px 12px;text-align:left;vertical-align:top}th{font-weight:500;color:var(--mute);background:var(--sf)}
tbody tr:hover{background:var(--rs)}
dl{display:grid;grid-template-columns:180px 1fr;gap:6px 16px;border:1px solid var(--ln);padding:12px 16px;background:var(--sf)}dt{color:var(--mute)}dd{margin:0}
.grid label{display:grid;grid-template-columns:180px 1fr;gap:16px;align-items:center}
input,textarea,select,button{font:inherit;color:var(--ink);background:var(--rs);border:1px solid var(--ln);border-radius:3px;padding:4px 8px}
input,textarea,select{width:100%}button{cursor:pointer}.primary{background:var(--ok);border-color:var(--ok);color:#fff}
details{margin:16px 0;border:1px solid var(--ln);padding:8px 12px;background:var(--sf)}summary{cursor:pointer;color:var(--info)}
.danger summary,.danger button{color:var(--fault)}.danger button{border-color:var(--fault);background:none}
.error{border-left:2px solid var(--fault);padding:6px 12px;background:var(--sf)}
`
