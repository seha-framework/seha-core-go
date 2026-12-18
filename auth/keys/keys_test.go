package keys

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRotateAndRetain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	if _, err := Load(dir); !errors.Is(err, ErrNoKey) {
		t.Fatalf("trousseau absent : %v", err)
	}
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	k1, _, err := Rotate(dir, t0)
	if err != nil {
		t.Fatal(err)
	}
	k2, removed, _ := Rotate(dir, t0) // same second: k2 must stay the most recent
	if len(removed) != 0 {
		t.Fatalf("retrait prématuré : %v", removed)
	}
	r, err := Load(dir)
	if err != nil || r.Active().ID != k2 || r.Lookup(k1) == nil {
		t.Fatalf("active=%s attendu %s ; k1 présent=%v ; %v", r.Active().ID, k2, r.Lookup(k1) != nil, err)
	}
	if string(r.Derive("refresh")) == string(r.Derive("csrf")) {
		t.Error("dérivations non séparées")
	}

	_, removed, _ = Rotate(dir, t0.Add(Retain+time.Minute))
	if len(removed) != 1 || removed[0] != k1 {
		t.Errorf("k1 devait être retirée : %v", removed)
	}
}

func TestRefusesOpenPermissionsAndSymlinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	kid, _, err := Rotate(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "signing", kid+".pem")
	os.Chmod(keyFile, 0o644)
	if _, err := Load(dir); err == nil {
		t.Error("clé lisible par tous acceptée")
	}
	os.Chmod(keyFile, 0o600)
	os.Chmod(dir, 0o755)
	if _, err := Load(dir); err == nil {
		t.Error("dossier ouvert accepté")
	}
	os.Chmod(dir, 0o700)

	secret := filepath.Join(dir, "secret.key")
	elsewhere := filepath.Join(t.TempDir(), "s")
	os.Rename(secret, elsewhere)
	if err := os.Symlink(elsewhere, secret); err == nil {
		if _, err := Load(dir); err == nil {
			t.Error("lien symbolique accepté")
		}
	}
}
