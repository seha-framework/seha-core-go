// Package paseto implements PASETO v4.public (Ed25519) and nothing else.
//
// No algorithm header is negotiated: the "v4.public." prefix is fixed,
// so the JWT algorithm confusion cannot happen.
package paseto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"github.com/seha-framework/seha-core-go/i18n"
	"strings"
)

const header = "v4.public."

// ErrInvalid covers every format or signature failure. It is deliberately
// undifferentiated: an attacker learns nothing about the cause.
var ErrInvalid = i18n.Sentinel("invalid PASETO token")

var b64 = base64.RawURLEncoding.Strict()

// pae implements the Pre-Authentication Encoding of the PASETO specification.
func pae(pieces ...[]byte) []byte {
	size := 8
	for _, p := range pieces {
		size += 8 + len(p)
	}
	out := make([]byte, 0, size)
	out = binary.LittleEndian.AppendUint64(out, uint64(len(pieces))&^(1<<63))
	for _, p := range pieces {
		out = binary.LittleEndian.AppendUint64(out, uint64(len(p))&^(1<<63))
		out = append(out, p...)
	}
	return out
}

// Sign returns a v4.public token. implicit is signed but not sent.
func Sign(sk ed25519.PrivateKey, message, footer, implicit []byte) string {
	sig := ed25519.Sign(sk, pae([]byte(header), message, footer, implicit))
	body := make([]byte, 0, len(message)+len(sig))
	body = append(append(body, message...), sig...)
	tok := header + b64.EncodeToString(body)
	if len(footer) > 0 {
		tok += "." + b64.EncodeToString(footer)
	}
	return tok
}

// Footer returns the UNVERIFIED footer, only to pick the key (kid).
func Footer(token string, max int) ([]byte, error) {
	if !strings.HasPrefix(token, header) {
		return nil, ErrInvalid
	}
	parts := strings.Split(token[len(header):], ".")
	switch len(parts) {
	case 1:
		return nil, nil
	case 2:
		if len(parts[1]) > b64.EncodedLen(max) {
			return nil, ErrInvalid
		}
		f, err := b64.DecodeString(parts[1])
		if err != nil || len(f) == 0 {
			return nil, ErrInvalid
		}
		return f, nil
	}
	return nil, ErrInvalid
}

// Verify checks the signature and returns the authenticated message.
func Verify(pk ed25519.PublicKey, token string, implicit []byte) ([]byte, error) {
	if len(pk) != ed25519.PublicKeySize || !strings.HasPrefix(token, header) {
		return nil, ErrInvalid
	}
	parts := strings.Split(token[len(header):], ".")
	if len(parts) > 2 {
		return nil, ErrInvalid
	}
	body, err := b64.DecodeString(parts[0])
	if err != nil || len(body) < ed25519.SignatureSize {
		return nil, ErrInvalid
	}
	var footer []byte
	if len(parts) == 2 {
		if footer, err = b64.DecodeString(parts[1]); err != nil || len(footer) == 0 {
			return nil, ErrInvalid
		}
	}
	msg := body[:len(body)-ed25519.SignatureSize]
	sig := body[len(body)-ed25519.SignatureSize:]
	if !ed25519.Verify(pk, pae([]byte(header), msg, footer, implicit), sig) {
		return nil, ErrInvalid
	}
	return msg, nil
}
