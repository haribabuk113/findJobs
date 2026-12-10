package postgres

import "math/rand/v2"

// Match the shard range enforced by migration 004.
func jobAnalyticsShard() int { return rand.IntN(32) }

// The columns on jobs provide the starting values for existing postings.
// Keep the aggregates in the projection so search can page before reading them.
const (
	jobViewsSQL            = `j.views + COALESCE((SELECT SUM(s.views)::bigint FROM job_analytics_shards s WHERE s.job_id = j.id), 0)`
	jobRecruiterActionsSQL = `j.recruiter_actions + COALESCE((SELECT SUM(s.recruiter_actions)::bigint FROM job_analytics_shards s WHERE s.job_id = j.id), 0)`
)
