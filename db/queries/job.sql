-- Background job queries. Times are the database's (now()), so replicas with skewed clocks agree on what's due
-- and whose lease has passed.

-- name: EnqueueJob :exec
INSERT INTO job (kind, payload, max_attempts) VALUES (@kind, @payload, @max_attempts);

-- name: RegisterRecurringJob :exec
INSERT INTO job (kind, unique_key, max_attempts) VALUES (@kind, @kind, @max_attempts)
ON CONFLICT (unique_key) DO NOTHING;

-- ClaimJobs leases up to max_jobs due jobs of the given kinds. Rows another worker is claiming are skipped, not
-- waited for. A claim counts as an attempt only for an enqueued job: a recurring job's row (unique_key set) is
-- rescheduled on its interval whatever happens, so its attempts stay 0 and it never dies, even after runs that were
-- never recorded (a pod killed mid-run).
-- name: ClaimJobs :many
UPDATE job
SET locked_until = now() + make_interval(secs => @lease_seconds::float8),
    attempts = CASE WHEN unique_key IS NULL THEN attempts + 1 ELSE attempts END
WHERE id IN (
    SELECT j.id FROM job j
    WHERE j.kind = ANY(@kinds::text[])
      AND j.run_at <= now()
      AND j.attempts < j.max_attempts
      AND (j.locked_until IS NULL OR j.locked_until < now())
    ORDER BY j.run_at
    LIMIT @max_jobs
    FOR UPDATE SKIP LOCKED
)
RETURNING id, kind, payload, attempts, max_attempts, locked_until;

-- DeleteJob deletes a job that succeeded, unless another worker has since reclaimed it.
-- name: DeleteJob :exec
DELETE FROM job WHERE id = @id AND locked_until = @locked_until;

-- RescheduleJob makes a job due again after delay_seconds, unless another worker has since reclaimed it.
-- name: RescheduleJob :exec
UPDATE job
SET run_at = now() + make_interval(secs => @delay_seconds::float8),
    locked_until = NULL,
    last_error = sqlc.narg('last_error'),
    attempts = CASE WHEN @reset_attempts::bool THEN 0 ELSE attempts END
WHERE id = @id AND locked_until = @locked_until;

-- PurgeJobs deletes up to batch_size of the jobs untouched for older_than_seconds that are dead, or of a kind no
-- handler runs.
--
-- The outer WHERE repeats the subquery's conditions. If a picked row changes before the delete reaches it (a dead
-- job re-armed by hand), the delete waits for its lock, then rechecks only the outer WHERE against the new row: with
-- the id alone, it would delete the re-armed job.
-- name: PurgeJobs :execrows
DELETE FROM job
WHERE id IN (
    SELECT id FROM job
    WHERE updated_at < now() - make_interval(secs => @older_than_seconds::float8)
      AND (attempts >= max_attempts OR kind <> ALL(@registered_kinds::text[]))
    LIMIT @batch_size
)
  AND updated_at < now() - make_interval(secs => @older_than_seconds::float8)
  AND (attempts >= max_attempts OR kind <> ALL(@registered_kinds::text[]));

-- JobStats is the queue's state per kind: jobs due and unclaimed, dead jobs, and how long the oldest due job
-- has waited past its run_at (0 when none is due).
-- name: JobStats :many
SELECT
    kind,
    count(*) FILTER (WHERE attempts < max_attempts AND run_at <= now()
        AND (locked_until IS NULL OR locked_until < now()))::bigint AS due,
    count(*) FILTER (WHERE attempts >= max_attempts)::bigint AS dead,
    coalesce(extract(epoch FROM now() - min(run_at) FILTER (WHERE attempts < max_attempts AND run_at <= now()
        AND (locked_until IS NULL OR locked_until < now()))), 0)::float8 AS lag_seconds
FROM job
GROUP BY kind;
