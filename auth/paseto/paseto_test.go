package paseto

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

// Vecteur 4-S-1 de paseto-standard/test-vectors (v4.json).
const (
	vecSecret = "b4cbfb43df4ce210727d953e4a713307fa19bb7d9f85041438d9e11b942a37741eb9dbbbbc047c03fd70604e0071f0987e16b28b757225c11f00415d0e20b1a2"
	vecMsg    = `{"data":"this is a signed message","exp":"2022-01-01T00:00:00+00:00"}`
	vecToken  = "v4.public.eyJkYXRhIjoidGhpcyBpcyBhIHNpZ25lZCBtZXNzYWdlIiwiZXhwIjoiMjAyMi0wMS0wMVQwMDowMDowMCswMDowMCJ9bg_XBBzds8lTZShVlwwKSgeKpLT3yukTw6JUz3W4h_ExsQV-P0V54zemZDcAxFaSeef1QlXEFtkqxT1ciiQEDA"
)

func TestOfficialVector(t *testing.T) {
	raw, _ := hex.DecodeString(vecSecret)
	sk := ed25519.PrivateKey(raw)
	if got := Sign(sk, []byte(vecMsg), nil, nil); got != vecToken {
		t.Fatalf("signature divergente du vecteur officiel\n obtenu  %s\n attendu %s", got, vecToken)
	}
	msg, err := Verify(sk.Public().(ed25519.PublicKey), vecToken, nil)
	if err != nil || string(msg) != vecMsg {
		t.Fatalf("vérification : %v", err)
	}
}
