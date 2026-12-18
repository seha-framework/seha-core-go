// Package keys manages the local key ring: Ed25519 signing keys and the master secret.
//
// Layout (directory 0700, files 0600, never a symbolic link):
//
//	<dir>/secret.key                    32 random bytes (hex), HMAC derivations
//	<dir>/signing/<kid>.pem             Ed25519 PKCS#8 key; kid = UTC timestamp + random suffix
//
// The active key is the most recent one. Older keys only verify, until a newer
// key is older than Retain.
package keys

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"github.com/seha-framework/seha-core-go/i18n"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Retain: how long a replaced key is kept (at least twice the maximum access token lifetime).
const Retain = 2 * time.Hour

const kidLayout = "20060102T150405Z"

var kidRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$`)

// ErrNoKey: no signing key; run "lode keys:rotate".
var ErrNoKey = i18n.New("no signing key: run \"./lode keys:rotate\"")

// Key is a signing key.
type Key struct {
	ID      string
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	Created time.Time
}

// Ring is the loaded key ring.
type Ring struct {
	keys   []*Key // oldest first
	byID   map[string]*Key
	secret []byte
}

// Active returns the current signing key.
func (r *Ring) Active() *Key { return r.keys[len(r.keys)-1] }

// Lookup returns a key by kid.
func (r *Ring) Lookup(kid string) *Key { return r.byID[kid] }

// Derive returns a key dedicated to one purpose (domain separation).
func (r *Ring) Derive(label string) []byte {
	m := hmac.New(sha256.New, r.secret)
	m.Write([]byte("seha/" + label))
	return m.Sum(nil)
}

// checkPrivate refuses a symbolic link or permissions open to group or others.
func checkPrivate(p string, dir bool) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return i18n.Errorf("%s: symbolic link refused", p)
	}
	if dir != fi.IsDir() {
		return i18n.Errorf("%s: unexpected file type", p)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return i18n.Errorf("%s: permissions %o too open (expected %o)", p, fi.Mode().Perm(), map[bool]os.FileMode{true: 0o700, false: 0o600}[dir])
	}
	return nil
}

// Load reads the key ring and fails on any anomaly.
func Load(dir string) (*Ring, error) {
	for _, d := range []string{dir, filepath.Join(dir, "signing")} {
		if err := checkPrivate(d, true); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, ErrNoKey
			}
			return nil, err
		}
	}
	secretPath := filepath.Join(dir, "secret.key")
	if err := checkPrivate(secretPath, false); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoKey
		}
		return nil, err
	}
	raw, err := os.ReadFile(secretPath)
	if err != nil {
		return nil, err
	}
	secret, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(secret) != 32 {
		return nil, i18n.Errorf("%s: 32 hexadecimal bytes expected", secretPath)
	}

	r := &Ring{byID: map[string]*Key{}, secret: secret}
	entries, err := os.ReadDir(filepath.Join(dir, "signing"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		kid, ok := strings.CutSuffix(e.Name(), ".pem")
		if !ok || !kidRe.MatchString(kid) {
			return nil, i18n.Errorf("signing/%s: unexpected file name", e.Name())
		}
		k, err := readKey(filepath.Join(dir, "signing", e.Name()), kid)
		if err != nil {
			return nil, err
		}
		r.keys = append(r.keys, k)
		r.byID[kid] = k
	}
	if len(r.keys) == 0 {
		return nil, ErrNoKey
	}
	sort.Slice(r.keys, func(i, j int) bool { return r.keys[i].ID < r.keys[j].ID })
	return r, nil
}

func readKey(p, kid string) (*Key, error) {
	if err := checkPrivate(p, false); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" || len(strings.TrimSpace(string(rest))) > 0 {
		return nil, i18n.Errorf("%s: PKCS#8 PEM expected", p)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, i18n.Errorf("%s: %w", p, err)
	}
	sk, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, i18n.Errorf("%s: Ed25519 key expected", p)
	}
	created, _ := time.Parse(kidLayout, kid[:len(kidLayout)])
	return &Key{ID: kid, Private: sk, Public: sk.Public().(ed25519.PublicKey), Created: created}, nil
}

func writePrivate(p string, data []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Rotate creates a new active key (and the master secret when missing), then
// removes keys replaced more than Retain ago. It returns the new kid and the removed kids.
func Rotate(dir string, now time.Time) (string, []string, error) {
	now = now.UTC()
	for _, d := range []string{dir, filepath.Join(dir, "signing")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", nil, err
		}
		if err := checkPrivate(d, true); err != nil {
			return "", nil, err
		}
	}
	secretPath := filepath.Join(dir, "secret.key")
	if _, err := os.Lstat(secretPath); errors.Is(err, fs.ErrNotExist) {
		s := make([]byte, 32)
		if _, err := rand.Read(s); err != nil {
			return "", nil, err
		}
		if err := writePrivate(secretPath, []byte(hex.EncodeToString(s)+"\n")); err != nil {
			return "", nil, err
		}
	}

	// Strictly increasing timestamps: the active key is the latest by kid,
	// even for two rotations within the same second.
	stamp := now.Truncate(time.Second)
	if prev, err := Load(dir); err == nil {
		if last := prev.Active().Created; !stamp.After(last) {
			stamp = last.Add(time.Second)
		}
	}

	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(sk)
	if err != nil {
		return "", nil, err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return "", nil, err
	}
	kid := stamp.Format(kidLayout) + "-" + hex.EncodeToString(suffix)
	if err := writePrivate(filepath.Join(dir, "signing", kid+".pem"),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return "", nil, err
	}

	ring, err := Load(dir)
	if err != nil {
		return "", nil, err
	}
	var removed []string
	for i := 0; i < len(ring.keys)-1; i++ {
		successor := ring.keys[i+1]
		if now.Sub(successor.Created) > Retain {
			p := filepath.Join(dir, "signing", ring.keys[i].ID+".pem")
			if err := os.Remove(p); err != nil {
				return kid, removed, err
			}
			removed = append(removed, ring.keys[i].ID)
		}
	}
	return kid, removed, nil
}
