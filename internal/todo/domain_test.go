package todo

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyCompletion(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	earlier := now.Add(-time.Hour)

	open := forSave{ID: uuid.New(), Name: "old"}
	completed := open.apply(ForUpdate{Name: "new", Completed: true}, now)
	assert.Equal(t, "new", completed.Name)
	require.NotNil(t, completed.CompletedAt)
	assert.Equal(t, now, *completed.CompletedAt)

	alreadyDone := forSave{CompletedAt: &earlier}
	stillDone := alreadyDone.apply(ForUpdate{Completed: true}, now)
	assert.Equal(t, earlier, *stillDone.CompletedAt, "re-completing keeps the original time")

	reopened := alreadyDone.apply(ForUpdate{Completed: false}, now)
	assert.Nil(t, reopened.CompletedAt)
}

func TestFilterCondition(t *testing.T) {
	yes, no := true, false
	for filter, want := range map[*bool]string{nil: "(1=1)", &yes: "completed_at IS NOT NULL", &no: "completed_at IS NULL"} {
		sql, _, err := Filter{Completed: filter}.condition().ToSql()
		require.NoError(t, err)
		assert.Equal(t, want, sql)
	}
}

func TestMapErrorPassesUnknownErrorsThrough(t *testing.T) {
	err := assert.AnError
	assert.Equal(t, err, mapError(err))
}
