-- +goose NO TRANSACTION

-- +goose Up
-- An interrupted concurrent build can leave an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS public.idx_applications_job_match_score;
CREATE INDEX CONCURRENTLY idx_applications_job_match_score
    ON public.applications (job_id, calculated_match_score_pct);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS public.idx_applications_job_match_score;
