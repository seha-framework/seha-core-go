package matcho

import (
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/schema"
)

func compileSchema(t *testing.T, s string) *schema.Schema {
	t.Helper()
	c, err := schema.Compile([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCheckAcrossRoutes(t *testing.T) {
	set, err := Compile(map[string]string{"posts/new": "{ draft }<if form.errors.title>{ form.messages.title }</if>\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !set.Has("posts/new") || set.Has("parts/x") {
		t.Fatal("Has")
	}
	get := compileSchema(t, `{"type":"object","additionalProperties":false,"properties":{"draft":{"type":"string","maxLength":9}}}`)
	post := compileSchema(t, `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"string","maxLength":9}}}`)
	if err := set.Check("posts/new", []Use{{Output: get}, {Input: post}}); err != nil {
		t.Fatal(err)
	}
	other := compileSchema(t, `{"type":"object","additionalProperties":false,"properties":{"draft":{"type":"integer"}}}`)
	if err := set.Check("posts/new", []Use{{Output: get}, {Output: other}, {Input: post}}); err == nil {
		t.Fatal("conflicting schemas accepted")
	}
}

func TestMessagesTranslated(t *testing.T) {
	i18n.SetLocale("fr")
	defer i18n.SetLocale("en")
	_, err := Compile(map[string]string{"page": "<p onclick=\"x\">\n"})
	if err == nil || !strings.Contains(err.Error(), "page.matcho:1 : les attributs on* sont interdits (onclick)") {
		t.Fatalf("%v", err)
	}
}

func TestForms(t *testing.T) {
	set, err := Compile(map[string]string{
		"a": "<p>x</p>\n", "b": `<part name="f">` + "\n", "parts/f": `<form method="post"></form>` + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if set.Forms("a") || !set.Forms("b") {
		t.Fatal("Forms")
	}
}
