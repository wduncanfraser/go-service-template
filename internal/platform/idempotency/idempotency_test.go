package idempotency_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
)

func TestFingerprintIsTheSHA256OfMethodPathAndBody(t *testing.T) {
	assert.Equal(t,
		"2cc696d6f2806d308e48e21842afcdfbac5cd80338b5484bc7e5b8aaaf9a959a",
		idempotency.Fingerprint("POST", "/api/v1/todo-lists", []byte(`{"name":"Groceries"}`)))
}

func TestFingerprintOfAReencodedBodyDiffers(t *testing.T) {
	assert.NotEqual(t,
		idempotency.Fingerprint("POST", "/api/v1/todo-lists", []byte(`{"name":"Groceries"}`)),
		idempotency.Fingerprint("POST", "/api/v1/todo-lists", []byte(`{"name": "Groceries"}`)))
}
