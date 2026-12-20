package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrSessionNotFound means no session is stored under the id.
var ErrSessionNotFound = errors.New("session not found")

// SessionStore keeps sessions in Valkey.
//
// Each session is stored at "session:<session-id>" with an expiry matching its token's expiry, and
// indexed per user in the sorted set "user:<user-id>:sessions", scored by expiry in epoch millis, so
// a user's live sessions can be listed. This is the same key layout as the Kotlin template.
type SessionStore struct {
	rdb redis.Cmdable
}

// NewSessionStore returns a store backed by rdb.
func NewSessionStore(rdb redis.Cmdable) *SessionStore { return &SessionStore{rdb: rdb} }

// Write stores the session under id and indexes it against its user.
func (s *SessionStore) Write(ctx context.Context, id string, session UserSession) error {
	value, err := json.Marshal(session) //nolint:gosec // tokens are stored server-side by design, never sent out
	if err != nil {
		return fmt.Errorf("encode session: %w", err)
	}
	_, err = s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.SetArgs(ctx, sessionKey(id), value, redis.SetArgs{ExpireAt: session.Expiration})
		p.ZAdd(ctx, userSessionsKey(session.UserID), redis.Z{Score: float64(session.Expiration.UnixMilli()), Member: id})
		return nil
	})
	if err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	return nil
}

// Read returns the session stored under id, or ErrSessionNotFound.
func (s *SessionStore) Read(ctx context.Context, id string) (UserSession, error) {
	value, err := s.rdb.Get(ctx, sessionKey(id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return UserSession{}, ErrSessionNotFound
	}
	if err != nil {
		return UserSession{}, fmt.Errorf("read session: %w", err)
	}
	var session UserSession
	if err := json.Unmarshal(value, &session); err != nil {
		return UserSession{}, fmt.Errorf("decode session: %w", err)
	}
	return session, nil
}

// Invalidate deletes the session and its user-index entry. Missing sessions are not an error.
func (s *SessionStore) Invalidate(ctx context.Context, id string) error {
	session, err := s.Read(ctx, id)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		return nil
	case err != nil:
		return err
	}
	_, err = s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.ZRem(ctx, userSessionsKey(session.UserID), id)
		p.Del(ctx, sessionKey(id))
		return nil
	})
	if err != nil {
		return fmt.Errorf("invalidate session: %w", err)
	}
	return nil
}

// ListByUser returns the user's live sessions, pruning expired index entries first.
func (s *SessionStore) ListByUser(ctx context.Context, userID string) ([]UserSession, error) {
	key := userSessionsKey(userID)
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	if err := s.rdb.ZRemRangeByScore(ctx, key, "-inf", now).Err(); err != nil {
		return nil, fmt.Errorf("prune user sessions: %w", err)
	}
	ids, err := s.rdb.ZRange(ctx, key, 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("list user sessions: %w", err)
	}
	if len(ids) == 0 {
		return []UserSession{}, nil
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = sessionKey(id)
	}
	values, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("read user sessions: %w", err)
	}
	sessions := make([]UserSession, 0, len(values))
	for _, v := range values {
		raw, ok := v.(string)
		if !ok {
			continue // expired between ZRANGE and MGET
		}
		var session UserSession
		if err := json.Unmarshal([]byte(raw), &session); err != nil {
			return nil, fmt.Errorf("decode session: %w", err)
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

func sessionKey(id string) string          { return "session:" + id }
func userSessionsKey(userID string) string { return "user:" + userID + ":sessions" }
