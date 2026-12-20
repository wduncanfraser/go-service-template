package authn

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const sessionIDBytes = 32

// Signer signs session ids carried in the cookie, as "<id>/<hex HMAC-SHA256(id)>", so a client
// can't forge or guess a session id. The session data itself never leaves Valkey.
type Signer struct{ key []byte }

// NewSigner returns a Signer using key.
func NewSigner(key []byte) Signer { return Signer{key: key} }

// Sign returns the cookie value for id.
func (s Signer) Sign(id string) string {
	return id + "/" + hex.EncodeToString(s.mac(id))
}

// Verify returns the session id from a cookie value, or false if the signature doesn't match.
func (s Signer) Verify(value string) (string, bool) {
	id, sig, ok := strings.Cut(value, "/")
	if !ok || id == "" {
		return "", false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return "", false
	}
	return id, hmac.Equal(got, s.mac(id))
}

func (s Signer) mac(id string) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write([]byte(id))
	return h.Sum(nil)
}

// newSessionID returns a random, unguessable session id.
func newSessionID() string {
	b := make([]byte, sessionIDBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b)
}
