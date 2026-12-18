// Package vault stores project secrets encrypted at rest in config/vault.sealed
// (XChaCha20-Poly1305, 256-bit key). The key never lives in the repository: it
// comes from SEHA_VAULT_KEY or, in the local environment only, from var/vault.key.
package vault

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// KeyEnv names the environment variable holding the base64 key.
	KeyEnv = "SEHA_VAULT_KEY"
	header = "SEHA-VAULT v1\n"
)

var (
	// File is the sealed file, relative to the project root.
	File = filepath.Join("config", "vault.sealed")
	// LocalKeyFile is the key file accepted in the local environment.
	LocalKeyFile = filepath.Join("var", "vault.key")

	nameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

	ErrNoVault = errors.New("vault: no config/vault.sealed")
	ErrNoKey   = errors.New("vault: no key (set " + KeyEnv + ")")
	ErrBadKey  = errors.New("vault: wrong key or altered file")
)

// Key is a 256-bit vault key.
type Key [chacha20poly1305.KeySize]byte

// String hides the key.
func (Key) String() string { return "[secret]" }

// GoString hides the key.
func (Key) GoString() string { return "[secret]" }

// Encode returns the key in the form expected by SEHA_VAULT_KEY.
func (k Key) Encode() string { return base64.RawURLEncoding.EncodeToString(k[:]) }

// NewKey draws a random key.
func NewKey() (Key, error) {
	var k Key
	_, err := rand.Read(k[:])
	return k, err
}

// ParseKey decodes a base64 (standard or URL, padded or not) 32-byte key.
func ParseKey(s string) (Key, error) {
	var k Key
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == len(k) {
			copy(k[:], b)
			return k, nil
		}
	}
	return k, errors.New("vault: key must be 32 bytes in base64")
}

// ValidName reports whether n can name a secret (environment variable style).
func ValidName(n string) bool { return nameRe.MatchString(n) }

// Source tells where a key was found.
type Source int

const (
	FromEnv Source = iota + 1
	FromFile
)

// FindKey looks for the key. The key file is only honoured when local is true,
// and only if no other user can read it.
func FindKey(root string, local bool) (Key, Source, error) {
	if v := os.Getenv(KeyEnv); v != "" {
		k, err := ParseKey(v)
		return k, FromEnv, err
	}
	if !local {
		return Key{}, 0, ErrNoKey
	}
	p := filepath.Join(root, LocalKeyFile)
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Key{}, 0, ErrNoKey
	}
	if err != nil {
		return Key{}, 0, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return Key{}, 0, fmt.Errorf("vault: %s must be a regular file with mode 0400 or 0600", LocalKeyFile)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return Key{}, 0, err
	}
	k, err := ParseKey(string(b))
	return k, FromFile, err
}

// WriteKeyFile stores k in var/vault.key with mode 0400.
func WriteKeyFile(root string, k Key) error {
	p := filepath.Join(root, LocalKeyFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return writeAtomic(p, []byte(k.Encode()+"\n"), 0o400)
}

// Exists reports whether the project has a sealed file.
func Exists(root string) bool {
	_, err := os.Lstat(filepath.Join(root, File))
	return err == nil
}

// Open decrypts the sealed file.
func Open(root string, k Key) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, File))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoVault
	}
	if err != nil {
		return nil, err
	}
	return decrypt(raw, k)
}

func decrypt(raw []byte, k Key) (map[string]string, error) {
	body, ok := bytes.CutPrefix(raw, []byte(header))
	if !ok {
		return nil, errors.New("vault: unknown file format")
	}
	blob, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(body)))
	if err != nil {
		return nil, errors.New("vault: unknown file format")
	}
	aead, err := chacha20poly1305.NewX(k[:])
	if err != nil {
		return nil, err
	}
	if len(blob) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrBadKey
	}
	plain, err := aead.Open(nil, blob[:aead.NonceSize()], blob[aead.NonceSize():], []byte(header))
	if err != nil {
		return nil, ErrBadKey
	}
	var m map[string]string
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, errors.New("vault: corrupt content")
	}
	for n := range m {
		if !ValidName(n) {
			return nil, fmt.Errorf("vault: invalid name %q", n)
		}
	}
	return m, nil
}

// Seal encrypts m and replaces the sealed file atomically.
func Seal(root string, k Key, m map[string]string) error {
	for n := range m {
		if !ValidName(n) {
			return fmt.Errorf("vault: invalid name %q (A-Z, 0-9, _)", n)
		}
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return err
	}
	aead, err := chacha20poly1305.NewX(k[:])
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plain)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	blob := aead.Seal(nonce, nonce, plain, []byte(header))
	out := header + base64.StdEncoding.EncodeToString(blob) + "\n"
	p := filepath.Join(root, File)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return writeAtomic(p, []byte(out), 0o400)
}

// Names returns the secret names, sorted.
func Names(m map[string]string) []string {
	n := make([]string, 0, len(m))
	for k := range m {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// Apply sets every vault entry as an environment variable, without overriding a
// variable that is already set. A project without a sealed file is left alone;
// a sealed file without a usable key is an error.
func Apply(root string, local bool) ([]string, error) {
	if !Exists(root) {
		return nil, nil
	}
	k, _, err := FindKey(root, local)
	if err != nil {
		return nil, err
	}
	m, err := Open(root, k)
	if err != nil {
		return nil, err
	}
	var set []string
	for _, n := range Names(m) {
		if _, ok := os.LookupEnv(n); ok {
			continue
		}
		if err := os.Setenv(n, m[n]); err != nil {
			return nil, err
		}
		set = append(set, n)
	}
	return set, nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vault-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
