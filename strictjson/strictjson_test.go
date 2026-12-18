package strictjson

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	v, err := Parse([]byte(`{"a":[1,2.5,"x",true,null],"b":{"c":12345678901234567890}}`), 8)
	if err != nil {
		t.Fatal(err)
	}
	b := v.(map[string]any)["b"].(map[string]any)
	if b["c"] != json.Number("12345678901234567890") {
		t.Errorf("précision perdue : %v", b["c"])
	}
}

func TestRejects(t *testing.T) {
	cases := map[string]error{
		`{"a":1,"a":2}`:          ErrDuplicateKey,
		`{"a":{"b":1,"b":1}}`:    ErrDuplicateKey,
		`[[[[1]]]]`:              ErrTooDeep,
		`{"a":1} {"b":2}`:        ErrTrailing,
		`{"a":1`:                 ErrSyntax,
		"{\"a\":\"\xff\"}":       ErrInvalidUTF8,
		`{"a":1,}`:               ErrSyntax,
		strings.Repeat("[", 100): ErrTooDeep,
	}
	for in, want := range cases {
		if _, err := Parse([]byte(in), 3); !errors.Is(err, want) {
			t.Errorf("%q : attendu %v, obtenu %v", in, want, err)
		}
	}
}
