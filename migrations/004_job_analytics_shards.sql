-- +goose Up
-- Existing counters remain on jobs as the baseline. New writes add durable deltas.
CREATE TABLE public.job_analytics_shards (
    job_id varchar(150) NOT NULL REFERENCES public.jobs(id) ON DELETE CASCADE,
    shard smallint NOT NULL CHECK (shard BETWEEN 0 AND 31),
    views bigint NOT NULL DEFAULT 0,
    outbound_clicks bigint NOT NULL DEFAULT 0,
    recruiter_actions bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (job_id, shard)
) WITH (fillfactor = 70);

-- +goose Down
-- Block counter writers before folding deltas back into the legacy columns.
LOCK TABLE public.jobs IN EXCLUSIVE MODE;
LOCK TABLE public.job_analytics_shards IN ACCESS EXCLUSIVE MODE;

UPDATE public.jobs j
SET views = j.views + totals.views,
    outbound_clicks = j.outbound_clicks + totals.outbound_clicks,
    recruiter_actions = j.recruiter_actions + totals.recruiter_actions
FROM (
    SELECT job_id, SUM(views) AS views, SUM(outbound_clicks) AS outbound_clicks,
           SUM(recruiter_actions) AS recruiter_actions
    FROM public.job_analytics_shards
    GROUP BY job_id
) totals
WHERE j.id = totals.job_id;

DROP TABLE public.job_analytics_shards;
