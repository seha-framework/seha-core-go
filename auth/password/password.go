// Package password hashes passwords with Argon2id only.
//
// PHC storage format: $argon2id$v=19$m=65536,t=3,p=1$<salt>$<hash>
package password

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	saltLen = 16
	keyLen  = 32
	// Limits when reading a stored hash: a hash altered in the database must not
	// be able to cause a denial of service (memory or time).
	maxMemoryKiB  = 1 << 21 // 2 GiB
	maxIterations = 16
	maxParallel   = 16
)

// Exported errors.
var (
	ErrPolicy    = i18n.Sentinel("password outside the policy")
	ErrMalformed = errors.New("malformed Argon2id hash")
)

// Params sets the cost and the policy.
type Params struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
	MinLength   int
	MaxLength   int
}

// Hasher hashes and verifies.
type Hasher struct {
	p     Params
	dummy string
}

var b64 = base64.RawStdEncoding.Strict()

// New returns a Hasher with a precomputed decoy hash.
func New(p Params) (*Hasher, error) {
	if p.MemoryKiB == 0 || p.Iterations == 0 || p.Parallelism == 0 {
		return nil, errors.New("incomplete Argon2id parameters")
	}
	h := &Hasher{p: p}
	d, err := h.hash(make([]byte, 24))
	if err != nil {
		return nil, err
	}
	h.dummy = d
	return h, nil
}

// CheckPolicy applies the minimum and maximum lengths (in characters).
func (h *Hasher) CheckPolicy(pw string) error {
	if !utf8.ValidString(pw) {
		return ErrPolicy
	}
	n := utf8.RuneCountInString(pw)
	if n < h.p.MinLength || n > h.p.MaxLength {
		return i18n.Errorf("%w: %d to %d characters", ErrPolicy, h.p.MinLength, h.p.MaxLength)
	}
	return nil
}

// Hash returns a hash once the policy is satisfied.
func (h *Hasher) Hash(pw string) (string, error) {
	if err := h.CheckPolicy(pw); err != nil {
		return "", err
	}
	return h.hash([]byte(pw))
}

func (h *Hasher) hash(pw []byte) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey(pw, salt, h.p.Iterations, h.p.MemoryKiB, h.p.Parallelism, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, h.p.MemoryKiB, h.p.Iterations, h.p.Parallelism,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

type decoded struct {
	m, t uint32
	p    uint8
	salt []byte
	key  []byte
}

func parse(enc string) (*decoded, error) {
	parts := strings.Split(enc, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return nil, ErrMalformed
	}
	var d decoded
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, ErrMalformed
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return nil, ErrMalformed
		}
		switch k {
		case "m":
			d.m = uint32(n)
		case "t":
			d.t = uint32(n)
		case "p":
			if n > 255 {
				return nil, ErrMalformed
			}
			d.p = uint8(n)
		default:
			return nil, ErrMalformed
		}
	}
	if d.m < 8 || d.m > maxMemoryKiB || d.t < 1 || d.t > maxIterations || d.p < 1 || d.p > maxParallel {
		return nil, ErrMalformed
	}
	var err error
	if d.salt, err = b64.DecodeString(parts[4]); err != nil || len(d.salt) < 8 || len(d.salt) > 64 {
		return nil, ErrMalformed
	}
	if d.key, err = b64.DecodeString(parts[5]); err != nil || len(d.key) < 16 || len(d.key) > 64 {
		return nil, ErrMalformed
	}
	return &d, nil
}

// Verify compares in constant time. rehash reports outdated parameters.
// A password outside the length limits is rejected without computing the real
// hash, but after a decoy computation (same timing).
func (h *Hasher) Verify(enc, pw string) (ok, rehash bool, err error) {
	if utf8.RuneCountInString(pw) > h.p.MaxLength || !utf8.ValidString(pw) {
		h.Dummy(pw)
		return false, false, nil
	}
	d, err := parse(enc)
	if err != nil {
		h.Dummy(pw)
		return false, false, err
	}
	got := argon2.IDKey([]byte(pw), d.salt, d.t, d.m, d.p, uint32(len(d.key)))
	if subtle.ConstantTimeCompare(got, d.key) != 1 {
		return false, false, nil
	}
	rehash = d.m < h.p.MemoryKiB || d.t < h.p.Iterations || d.p != h.p.Parallelism || len(d.key) != keyLen
	return true, rehash, nil
}

// Dummy costs as much as a real verification (unknown account).
func (h *Hasher) Dummy(pw string) {
	if len(pw) > 4*h.p.MaxLength {
		pw = pw[:4*h.p.MaxLength]
	}
	_, _, _ = h.verifyRaw(h.dummy, pw)
}

func (h *Hasher) verifyRaw(enc, pw string) (bool, bool, error) {
	d, err := parse(enc)
	if err != nil {
		return false, false, err
	}
	got := argon2.IDKey([]byte(pw), d.salt, d.t, d.m, d.p, uint32(len(d.key)))
	return subtle.ConstantTimeCompare(got, d.key) == 1, false, nil
}
