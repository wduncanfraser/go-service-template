package idempotency

import (
	"bytes"
	"io"
	"net/http"
)

// FingerprintRequests puts the fingerprint of each request that sends an Idempotency-Key in its context, for
// NewRequest, and restores the body for the handler. Install it after the body limit and the contract validator, so
// the body it reads is already bounded and known to be JSON.
func FingerprintRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, sent := r.Header[http.CanonicalHeaderKey(Header)]; !sent {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			// Without a fingerprint, NewRequest fails the create: it's a 500, never a create without its key.
			next.ServeHTTP(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		ctx := WithFingerprint(r.Context(), Fingerprint(r.Method, r.URL.Path, body))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
