package password

import (
	"errors"
	"strings"
	"testing"
)

var weak = Params{MemoryKiB: 8192, Iterations: 1, Parallelism: 1, MinLength: 12, MaxLength: 128}

func TestHashVerify(t *testing.T) {
	h, err := New(weak)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "$argon2id$v=19$m=8192,t=1,p=1$") {
		t.Errorf("format : %s", enc)
	}
	other, _ := h.Hash("correct horse battery")
	if other == enc {
		t.Error("sel non aléatoire")
	}
	if ok, rehash, err := h.Verify(enc, "correct horse battery"); !ok || rehash || err != nil {
		t.Errorf("vérification : %v %v %v", ok, rehash, err)
	}
	if ok, _, _ := h.Verify(enc, "correct horse batterY"); ok {
		t.Error("mauvais mot de passe accepté")
	}

	stronger := weak
	stronger.MemoryKiB = 16384
	h2, _ := New(stronger)
	if ok, rehash, _ := h2.Verify(enc, "correct horse battery"); !ok || !rehash {
		t.Error("re-hachage non signalé après hausse des paramètres")
	}
}

func TestPolicy(t *testing.T) {
	h, _ := New(weak)
	for _, pw := range []string{"court", strings.Repeat("a", 129), "\xff\xfe invalide utf8"} {
		if _, err := h.Hash(pw); !errors.Is(err, ErrPolicy) {
			t.Errorf("%q : %v", pw, err)
		}
	}
	if _, err := h.Hash(strings.Repeat("é", 12)); err != nil {
		t.Errorf("longueur comptée en caractères : %v", err)
	}
}

func TestMalformedStoredHash(t *testing.T) {
	h, _ := New(weak)
	bad := []string{
		"",
		"$argon2i$v=19$m=8192,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=16$m=8192,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=99999999,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", // memory DoS
		"$argon2id$v=19$m=8192,t=999,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",   // DoS temps
		"$argon2id$v=19$m=8192,t=1,p=1,x=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=8192,t=1,p=1$!!$aGFzaGhhc2hoYXNoaGFzaA",
	}
	for _, enc := range bad {
		if ok, _, err := h.Verify(enc, "correct horse battery"); ok || err == nil {
			t.Errorf("%q : ok=%v err=%v", enc, ok, err)
		}
	}
}
