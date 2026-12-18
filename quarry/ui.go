package quarry

import (
	_ "embed"
	"fmt"
	"html/template"

	"github.com/seha-framework/seha-core-go/i18n"
)

const layout = `{{define "layout"}}<!doctype html>
<html lang="{{locale}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} · quarry</title><link rel="stylesheet" href="/quarry.css"></head>
<body><header><a class="brand" href="/">lode quarry</a><span class="mono">{{.Engine}}</span><span class="mono">{{.Database}}</span><span class="local">{{t "local only"}}</span></header>
<div class="frame"><nav><a href="/sql" class="{{if eq .Current "/sql"}}on{{end}}">{{t "SQL console"}}</a><h2>{{t "Tables"}}</h2>
{{range .Tables}}<a class="mono {{if eq $.Current .Name}}on{{end}}" href="/t/{{.Name}}">{{.Name}}</a>{{end}}</nav>
<main><h1>{{.Title}}</h1>{{if .Notice}}<p class="notice">{{.Notice}}</p>{{end}}{{if .Error}}<p class="error mono">{{.Error}}</p>{{end}}{{template "body" .}}</main></div></body></html>{{end}}`

var bodies = map[string]string{
	"home": `{{define "body"}}<table><thead><tr><th>{{t "Table"}}</th><th class="num">{{t "Rows"}}</th><th>{{t "Columns"}}</th><th></th></tr></thead><tbody>
{{range .Body}}<tr><td class="mono"><a href="/t/{{.Name}}">{{.Name}}</a></td><td class="num mono">{{.Rows}}</td><td class="num mono">{{len .Columns}}</td><td>{{if .ReadOnly}}<span class="tag">{{t "read-only"}}</span>{{end}}</td></tr>{{end}}
</tbody></table>{{end}}`,

	"browse": `{{define "body"}}{{with .Body}}{{template "tabs" .T}}
<form class="bar" method="get"><label>{{t "Filter"}} <select name="col">{{range .Cols}}<option value="{{.Name}}" {{if eq $.Body.FilterCol .Name}}selected{{end}}>{{.Name}}</option>{{end}}</select></label>
<input name="q" value="{{.Q}}" placeholder="{{t "contains"}}">{{if .Sort}}<input type="hidden" name="sort" value="{{.Sort}}"><input type="hidden" name="dir" value="{{.Dir}}">{{end}}
<button>{{t "Apply"}}</button>{{if .Q}}<a href="/t/{{.T.Name}}">{{t "Clear"}}</a>{{end}}
<span class="grow"></span><span class="mute mono">{{.Matched}} {{t "rows"}}</span>{{if and (not .T.ReadOnly) .T.PK}}<a class="primary" href="/t/{{.T.Name}}/edit">{{t "New row"}}</a>{{end}}</form>
{{if .Rows}}<div class="scroll"><table><thead><tr>{{if and (not .T.ReadOnly) .T.PK}}<th></th>{{end}}{{range .Cols}}<th><a href="?sort={{.Name}}&dir={{if and (eq $.Body.Sort .Name) (eq $.Body.Dir "asc")}}desc{{else}}asc{{end}}{{if $.Body.Q}}&col={{$.Body.FilterCol}}&q={{$.Body.Q}}{{end}}">{{.Name}}{{if eq $.Body.Sort .Name}} {{if eq $.Body.Dir "asc"}}↑{{else}}↓{{end}}{{end}}</a></th>{{end}}</tr></thead><tbody>
{{range $i, $row := .Rows}}<tr>{{if and (not $.Body.T.ReadOnly) $.Body.T.PK}}<td><a href="/t/{{$.Body.T.Name}}/edit?pk={{index $.Body.Keys $i}}">{{t "Edit"}}</a></td>{{end}}{{range $row}}<td class="mono">{{if .Null}}<span class="null">NULL</span>{{else}}{{.Text}}{{end}}</td>{{end}}</tr>{{end}}
</tbody></table></div>
<p class="pager">{{if .Prev}}<a href="{{.Prev}}">{{t "Previous"}}</a>{{end}}<span class="mono">{{.Page}} / {{.Pages}}</span>{{if .Next}}<a href="{{.Next}}">{{t "Next"}}</a>{{end}}</p>
{{else}}<p class="mute">{{t "No rows."}}</p>{{end}}{{if secrets .T}}<p class="mute">{{t "Secret columns are hidden."}}</p>{{end}}{{end}}{{end}}`,

	"structure": `{{define "body"}}{{template "tabs" .Body}}<table><thead><tr><th>{{t "Column"}}</th><th>{{t "Type"}}</th><th>{{t "Null"}}</th><th>{{t "Default"}}</th><th>{{t "Key"}}</th><th></th></tr></thead><tbody>
{{range .Body.Columns}}<tr><td class="mono">{{.Name}}</td><td class="mono">{{.Type}}</td><td>{{if .Nullable}}{{t "yes"}}{{else}}{{t "no"}}{{end}}</td><td class="mono">{{.Default}}</td><td>{{if .Primary}}<span class="tag">PK</span>{{end}}</td><td>{{if .Secret}}<span class="tag">{{t "hidden"}}</span>{{end}}</td></tr>{{end}}
</tbody></table>{{end}}`,

	"edit": `{{define "body"}}{{with .Body}}{{template "tabs" .T}}<form method="post" class="edit"><input type="hidden" name="_csrf" value="{{$.CSRF}}"><input type="hidden" name="pk" value="{{.Key}}">
{{range .Fields}}<div class="row"><label class="mono" for="v_{{.Name}}">{{.Name}}</label><span class="mute mono">{{.Type}}</span>
{{if and (not $.Body.New) .Primary}}<span class="mono">{{.Value}}</span>{{else}}<textarea id="v_{{.Name}}" name="v_{{.Name}}" rows="1">
{{.Value}}</textarea>{{if .Nullable}}<label class="nul"><input type="checkbox" name="null_{{.Name}}" value="1" {{if .Null}}checked{{end}}> NULL</label>{{end}}{{end}}
{{if not $.Body.New}}<input type="hidden" name="o_{{.Name}}" value="{{.Value}}">{{if .Null}}<input type="hidden" name="onull_{{.Name}}" value="1">{{end}}{{end}}</div>{{end}}
<div class="actions"><button class="primary">{{t "Save"}}</button>{{if not .New}}<a class="danger" href="/t/{{.T.Name}}/delete?pk={{.Key}}">{{t "Delete"}}</a>{{end}}<a href="/t/{{.T.Name}}">{{t "Cancel"}}</a></div></form>
{{if .New}}<p class="mute">{{t "Empty fields take the column default."}}</p>{{end}}{{if secrets .T}}<p class="mute">{{t "Secret columns are hidden."}}</p>{{end}}{{end}}{{end}}`,

	"delete": `{{define "body"}}{{with .Body}}{{template "tabs" .T}}<p>{{t "Delete this row? This cannot be undone."}}</p><table><tbody>{{range .Fields}}<tr><td class="mono">{{.Name}}</td><td class="mono">{{if .Null}}NULL{{else}}{{.Value}}{{end}}</td></tr>{{end}}</tbody></table>
<form method="post" class="actions"><input type="hidden" name="_csrf" value="{{$.CSRF}}"><input type="hidden" name="pk" value="{{.Key}}"><button class="danger">{{t "Delete"}}</button><a href="/t/{{.T.Name}}/edit?pk={{.Key}}">{{t "Cancel"}}</a></form>{{end}}{{end}}`,

	"message": `{{define "body"}}<p><a href="/">{{t "Tables"}}</a></p>{{end}}`,

	"sql": `{{define "body"}}{{with .Body}}<form method="post" class="sql"><input type="hidden" name="_csrf" value="{{$.CSRF}}"><textarea name="q" rows="6" class="mono" spellcheck="false">
{{.Query}}</textarea>
<div class="actions"><button class="primary">{{t "Run"}}</button><label><input type="checkbox" name="write" value="1" {{if .Write}}checked{{end}}> {{t "I confirm this statement can change data"}}</label></div></form>
{{if .Ran}}<p class="mute mono">{{.Took}}{{if not .Cols}} · {{.Affected}} {{t "rows affected"}}{{end}}</p>{{end}}
{{if .Cols}}<div class="scroll"><table><thead><tr>{{range .Cols}}<th class="mono">{{.}}</th>{{end}}</tr></thead><tbody>{{range .Rows}}<tr>{{range .}}<td class="mono">{{if .Null}}<span class="null">NULL</span>{{else}}{{.Text}}{{end}}</td>{{end}}</tr>{{end}}</tbody></table></div>{{if .More}}<p class="mute">{{printf (t "First %d rows shown.") 500}}</p>{{end}}{{end}}{{end}}{{end}}`,
}

const tabs = `{{define "tabs"}}<p class="tabs"><a href="/t/{{.Name}}">{{t "Data"}}</a><a href="/t/{{.Name}}/structure">{{t "Structure"}}</a>{{if .ReadOnly}}<span class="tag">{{t "read-only"}}</span>{{else if not .PK}}<span class="tag">{{t "no single primary key: read-only"}}</span>{{end}}</p>{{end}}`

func parsePages() map[string]*template.Template {
	funcs := template.FuncMap{
		"t":      i18n.T,
		"locale": i18n.Locale,
		"secrets": func(t *Table) bool {
			for _, c := range t.Columns {
				if c.Secret {
					return true
				}
			}
			return false
		},
	}
	out := map[string]*template.Template{}
	for name, body := range bodies {
		t := template.Must(template.New(name).Funcs(funcs).Parse(layout))
		template.Must(t.Parse(tabs))
		template.Must(t.Parse(body))
		out[name] = t
	}
	if len(out) != len(bodies) {
		panic(fmt.Sprintf("quarry: %d pages", len(out)))
	}
	return out
}

//go:embed quarry.css
var css string
