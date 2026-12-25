-- Idempotency key queries. Times are the database's (now()), so replicas with skewed clocks agree on which keys have
-- expired.

-- ClaimIdempotencyKey inserts a key's row, or takes over a row of the same key older than ttl_seconds. Run it in the
-- create's transaction: the row is then locked until that commits, and a concurrent request with the same key waits
-- here for it. One row affected means this request owns the key; none means a live row has it.
-- name: ClaimIdempotencyKey :execrows
INSERT INTO idempotency_key (user_id, key, fingerprint) VALUES (@user_id, @key, @fingerprint)
ON CONFLICT (user_id, key) DO UPDATE
SET fingerprint = excluded.fingerprint, response_status = NULL, response_body = NULL, created_at = now()
WHERE idempotency_key.created_at <= now() - make_interval(secs => @ttl_seconds::float8);

-- GetIdempotencyKey reads a key's row, as committed by the request that owns it.
-- name: GetIdempotencyKey :one
SELECT fingerprint, response_status, response_body FROM idempotency_key WHERE user_id = @user_id AND key = @key;

-- CompleteIdempotencyKey stores the response a retry of the key replays. Run it in the transaction that claimed it.
-- name: CompleteIdempotencyKey :exec
UPDATE idempotency_key SET response_status = @response_status, response_body = @response_body
WHERE user_id = @user_id AND key = @key;

-- PurgeIdempotencyKeys deletes up to batch_size of the keys older than ttl_seconds.
--
-- The outer WHERE repeats the age check. If a picked key is taken over before the delete reaches it
-- (ClaimIdempotencyKey resets created_at), the delete waits for its lock, then rechecks only the outer WHERE against
-- the new row: with the key alone, it would delete the key just taken over, and a retry would create again.
-- name: PurgeIdempotencyKeys :execrows
DELETE FROM idempotency_key
WHERE (user_id, key) IN (
    SELECT user_id, key FROM idempotency_key
    WHERE created_at <= now() - make_interval(secs => @ttl_seconds::float8)
    LIMIT @batch_size
)
  AND created_at <= now() - make_interval(secs => @ttl_seconds::float8);
