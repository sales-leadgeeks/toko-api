package jobs

import (
	"context"

	"github.com/noah-isme/backend-toko/internal/recommendations"
)

// RecommendationPairsJobName is the job's name and lock suffix.
const RecommendationPairsJobName = "recommendation_pairs"

// RecommendationPairsJob counts again which products are bought and looked at
// together.
type RecommendationPairsJob struct {
	Pairs *recommendations.Pairs
	// Enabled is RECOMMENDATIONS_V2_ENABLED. Without it a run does nothing.
	Enabled bool
}

// Name implements Job.
func (j *RecommendationPairsJob) Name() string { return RecommendationPairsJobName }

// Run implements Job.
func (j *RecommendationPairsJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	if !j.Enabled {
		return res, nil
	}
	counts, err := j.Pairs.Rebuild(ctx)
	res.Add("stores", counts.Stores)
	res.Add("pairs_saved", counts.Saved)
	res.Add("pairs_deleted", counts.Deleted)
	res.Add("batches_deferred", counts.Deferred)
	res.Add("surplus_views_deleted", counts.SurplusViews)
	return res, err
}
