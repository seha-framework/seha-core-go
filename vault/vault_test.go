package vault_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/vault"
)

func TestSealOpen(t *testing.T) {
	root := t.TempDir()
	k, _ := vault.NewKey()
	in := map[string]string{"DATABASE_URL": "postgres://u:p@h/db", "API_TOKEN": "x"}
	if err := vault.Seal(root, k, in); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, vault.File))
	if strings.Contains(string(raw), "postgres") || strings.Contains(string(raw), "DATABASE_URL") {
		t.Fatal("plaintext in sealed file")
	}
	fi, _ := os.Stat(filepath.Join(root, vault.File))
	if fi.Mode().Perm() != 0o400 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	out, err := vault.Open(root, k)
	if err != nil || out["DATABASE_URL"] != in["DATABASE_URL"] || len(out) != 2 {
		t.Fatalf("%v %v", out, err)
	}
	other, _ := vault.NewKey()
	if _, err := vault.Open(root, other); !errors.Is(err, vault.ErrBadKey) {
		t.Errorf("wrong key: %v", err)
	}
	// Flip one byte of the ciphertext.
	b := []byte(string(raw))
	b[len(b)-5] ^= 1
	os.Chmod(filepath.Join(root, vault.File), 0o600)
	os.WriteFile(filepath.Join(root, vault.File), b, 0o600)
	if _, err := vault.Open(root, k); err == nil {
		t.Error("altered file accepted")
	}
	if err := vault.Seal(root, k, map[string]string{"lower": "x"}); err == nil {
		t.Error("invalid name accepted")
	}
}

func TestKeySources(t *testing.T) {
	root := t.TempDir()
	t.Setenv(vault.KeyEnv, "")
	if _, _, err := vault.FindKey(root, true); !errors.Is(err, vault.ErrNoKey) {
		t.Fatal(err)
	}
	k, _ := vault.NewKey()
	if err := vault.WriteKeyFile(root, k); err != nil {
		t.Fatal(err)
	}
	got, src, err := vault.FindKey(root, true)
	if err != nil || got != k || src != vault.FromFile {
		t.Fatalf("file key: %v %v", src, err)
	}
	if _, _, err := vault.FindKey(root, false); !errors.Is(err, vault.ErrNoKey) {
		t.Error("key file honoured outside local")
	}
	p := filepath.Join(root, vault.LocalKeyFile)
	os.Chmod(p, 0o644)
	if _, _, err := vault.FindKey(root, true); err == nil {
		t.Error("world-readable key file accepted")
	}
	t.Setenv(vault.KeyEnv, k.Encode())
	if got, src, err := vault.FindKey(root, false); err != nil || got != k || src != vault.FromEnv {
		t.Errorf("env key: %v %v", src, err)
	}
	t.Setenv(vault.KeyEnv, "short")
	if _, _, err := vault.FindKey(root, false); err == nil {
		t.Error("short key accepted")
	}
	if s := k.String(); s != "[secret]" {
		t.Error("key printed")
	}
}

func TestApply(t *testing.T) {
	root := t.TempDir()
	k, _ := vault.NewKey()
	t.Setenv(vault.KeyEnv, k.Encode())
	if err := vault.Seal(root, k, map[string]string{"SEHA_T_A": "vault", "SEHA_T_B": "vault"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEHA_T_A", "env")
	os.Unsetenv("SEHA_T_B")
	t.Cleanup(func() { os.Unsetenv("SEHA_T_B") })
	set, err := vault.Apply(root, false)
	if err != nil || len(set) != 1 || os.Getenv("SEHA_T_A") != "env" || os.Getenv("SEHA_T_B") != "vault" {
		t.Fatalf("%v %v", set, err)
	}
	t.Setenv(vault.KeyEnv, "")
	if _, err := vault.Apply(root, false); err == nil {
		t.Error("sealed file without key accepted")
	}
}
