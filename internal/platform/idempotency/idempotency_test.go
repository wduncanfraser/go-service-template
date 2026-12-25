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

func TestFingerprintIgnoresTheIdsCase(t *testing.T) {
	body := []byte(`{"name":"Cook dinner"}`)
	assert.Equal(t,
		idempotency.Fingerprint("POST", "/api/v1/todo-lists/a1b2c3d4-0000-4000-8000-00000000000f/todos", body),
		idempotency.Fingerprint("POST", "/api/v1/todo-lists/A1B2C3D4-0000-4000-8000-00000000000F/todos", body))
}

func TestFingerprintOfAReencodedBodyDiffers(t *testing.T) {
	assert.NotEqual(t,
		idempotency.Fingerprint("POST", "/api/v1/todo-lists", []byte(`{"name":"Groceries"}`)),
		idempotency.Fingerprint("POST", "/api/v1/todo-lists", []byte(`{"name": "Groceries"}`)))
}
