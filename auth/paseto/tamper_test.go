package paseto

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
)

func TestTampering(t *testing.T) {
	pk, sk, _ := ed25519.GenerateKey(rand.Reader)
	otherPK, _, _ := ed25519.GenerateKey(rand.Reader)
	tok := Sign(sk, []byte(`{"sub":"a"}`), []byte(`{"kid":"k1"}`), []byte("aud"))

	if _, err := Verify(pk, tok, []byte("aud")); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"autre clé":            "",
		"assertion implicite":  "",
		"préfixe local":        "v4.local." + tok[len(header):],
		"préfixe v3":           "v3.public." + tok[len(header):],
		"pied modifié":         tok[:strings.LastIndexByte(tok, '.')+1] + b64.EncodeToString([]byte(`{"kid":"k2"}`)),
		"pied retiré":          tok[:strings.LastIndexByte(tok, '.')],
		"segment en trop":      tok + ".AAAA",
		"base64 hors alphabet": tok[:len(header)] + "+" + tok[len(header)+1:],
		"base64 avec bourrage": tok[:strings.LastIndexByte(tok, '.')] + "=" + tok[strings.LastIndexByte(tok, '.'):],
		"tronqué":              tok[:len(header)+10],
	}
	for name, v := range bad {
		var err error
		switch name {
		case "autre clé":
			_, err = Verify(otherPK, tok, []byte("aud"))
		case "assertion implicite":
			_, err = Verify(pk, tok, []byte("autre"))
		default:
			_, err = Verify(pk, v, []byte("aud"))
		}
		if err == nil {
			t.Errorf("%s : accepté", name)
		}
	}
	// One byte changed in the signed message.
	raw := []byte(tok)
	raw[len(header)+3] ^= 1
	if _, err := Verify(pk, string(raw), []byte("aud")); err == nil {
		t.Error("message altéré accepté")
	}
	if f, err := Footer(tok, 64); err != nil || string(f) != `{"kid":"k1"}` {
		t.Errorf("pied : %q %v", f, err)
	}
	if _, err := Footer(tok, 4); err == nil {
		t.Error("pied surdimensionné accepté")
	}
}

func TestPAE(t *testing.T) {
	// Examples from the PASETO specification (Common.md, PAE).
	if got := pae(); string(got) != "\x00\x00\x00\x00\x00\x00\x00\x00" {
		t.Errorf("PAE([]) = %q", got)
	}
	if got := pae([]byte("test")); string(got) != "\x01\x00\x00\x00\x00\x00\x00\x00\x04\x00\x00\x00\x00\x00\x00\x00test" {
		t.Errorf("PAE([test]) = %q", got)
	}
}
