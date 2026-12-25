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

// storeTimeout bounds each store call as a whole. The client retries a command whose connection dropped (as after a
// Valkey restart), and each attempt has its own timeout; this caps their sum, so a stalled or unreachable Valkey fails
// the request after 3 seconds instead of holding it through every retry.
const storeTimeout = 3 * time.Second

// SessionStore keeps sessions in Redis.
//
// Each call gives up after storeTimeout in all, retries included.
//
// Each session is stored at "session:<session-id>" with an expiry matching its token's expiry, and
// indexed per user in the sorted set "user:<user-id>:sessions", scored by expiry in epoch millis, so
// a user's live sessions can be listed. The index expires with the user's longest-lived session, so
// it doesn't outlive them.
type SessionStore struct {
	rdb redis.Cmdable
}

// NewSessionStore returns a store backed by rdb.
func NewSessionStore(rdb redis.Cmdable) *SessionStore { return &SessionStore{rdb: rdb} }

// Write stores the session under id and indexes it against its user. It also removes the index's
// expired entries and makes the index expire no sooner than this session: NX sets an expiry on an
// index that has none, and GT extends one that ends sooner, so an earlier-expiring session never
// shortens it.
func (s *SessionStore) Write(ctx context.Context, id string, session UserSession) error {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	value, err := json.Marshal(session) //nolint:gosec // tokens are stored server-side by design, never sent out
	if err != nil {
		return fmt.Errorf("encode session: %w", err)
	}
	index := userSessionsKey(session.UserID)
	expiresAt := session.Expiration.UnixMilli()
	_, err = s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.SetArgs(ctx, sessionKey(id), value, redis.SetArgs{ExpireAt: session.Expiration})
		p.ZRemRangeByScore(ctx, index, "-inf", strconv.FormatInt(time.Now().UnixMilli(), 10))
		p.ZAdd(ctx, index, redis.Z{Score: float64(expiresAt), Member: id})
		p.Do(ctx, "PEXPIREAT", index, expiresAt, "NX")
		p.Do(ctx, "PEXPIREAT", index, expiresAt, "GT")
		return nil
	})
	if err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	return nil
}

// replaceRefreshedScript stores a refreshed session only if the stored one still has the refresh token the refresh
// used. KEYS: the session, the user's index. ARGV: that refresh token, the new session, its expiry and the current
// time in epoch millis, the session id. One script, so nothing changes the session between the check and the write.
var replaceRefreshedScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if not current or cjson.decode(current).refreshToken ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2], 'PXAT', ARGV[3])
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[4])
redis.call('ZADD', KEYS[2], ARGV[3], ARGV[5])
redis.call('PEXPIREAT', KEYS[2], ARGV[3], 'NX')
redis.call('PEXPIREAT', KEYS[2], ARGV[3], 'GT')
return 1
`)

// ReplaceRefreshed stores session, a refresh of the one stored under id, only if that one is still stored with
// previousRefreshToken, the refresh token the refresh used. A session deleted in the meantime (a logout) stays
// deleted, and one another request refreshed first is kept. It indexes the session like Write. It reports whether
// it stored the session.
func (s *SessionStore) ReplaceRefreshed(
	ctx context.Context, id, previousRefreshToken string, session UserSession,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	value, err := json.Marshal(session) //nolint:gosec // tokens are stored server-side by design, never sent out
	if err != nil {
		return false, fmt.Errorf("encode session: %w", err)
	}
	replaced, err := replaceRefreshedScript.Run(ctx, s.rdb,
		[]string{sessionKey(id), userSessionsKey(session.UserID)},
		previousRefreshToken, value, session.Expiration.UnixMilli(), time.Now().UnixMilli(), id,
	).Int()
	if err != nil {
		return false, fmt.Errorf("replace refreshed session: %w", err)
	}
	return replaced == 1, nil
}

// Read returns the session stored under id, or ErrSessionNotFound.
func (s *SessionStore) Read(ctx context.Context, id string) (UserSession, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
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
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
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
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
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
