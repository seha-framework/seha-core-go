// Package strictjson parses JSON and refuses what encoding/json tolerates:
// invalid UTF-8, duplicate keys, excessive depth, data after the value.
// Numbers are kept as json.Number (no loss of precision).
package strictjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"unicode/utf8"
)

// Exported errors.
var (
	ErrInvalidUTF8  = i18n.Sentinel("invalid UTF-8")
	ErrDuplicateKey = i18n.Sentinel("duplicate key")
	ErrTooDeep      = i18n.Sentinel("maximum depth exceeded")
	ErrTrailing     = i18n.Sentinel("data after the JSON value")
	ErrSyntax       = i18n.Sentinel("malformed JSON")
)

// Parse returns map[string]any, []any, string, json.Number, bool or nil.
func Parse(data []byte, maxDepth int) (any, error) {
	if !utf8.Valid(data) {
		return nil, ErrInvalidUTF8
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := value(dec, 0, maxDepth)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrTrailing
	}
	return v, nil
}

func value(dec *json.Decoder, depth, max int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSyntax, err)
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth+1 > max {
		return nil, ErrTooDeep
	}
	switch d {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrSyntax, err)
			}
			key, ok := kt.(string)
			if !ok {
				return nil, ErrSyntax
			}
			if _, dup := obj[key]; dup {
				return nil, fmt.Errorf("%w: %q", ErrDuplicateKey, key)
			}
			v, err := value(dec, depth+1, max)
			if err != nil {
				return nil, err
			}
			obj[key] = v
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSyntax, err)
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			v, err := value(dec, depth+1, max)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSyntax, err)
		}
		return arr, nil
	}
	return nil, ErrSyntax
}
