package obs

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func TestJobMetrics(t *testing.T) {
	const job = "metrics_test"
	JobStarted(job, 90*time.Second)
	require.Equal(t, 90.0, testutil.ToFloat64(jobInterval.WithLabelValues(job)))
	require.Zero(t, testutil.ToFloat64(jobLastSuccess.WithLabelValues(job)), "a job that never succeeded is visible")

	JobRun(job, JobSkipped, time.Second, nil)
	JobRun(job, JobError, time.Second, map[string]int{JobItemsErrors: 2})
	JobRun(job, JobInterrupted, time.Second, nil)
	require.Zero(t, testutil.ToFloat64(jobLastSuccess.WithLabelValues(job)))
	require.Equal(t, 2.0, testutil.ToFloat64(jobItemsTotal.WithLabelValues(job, JobItemsErrors)))

	JobRun(job, JobSuccess, time.Second, map[string]int{"done": 3, "none": 0})
	require.InDelta(t, float64(time.Now().Unix()), testutil.ToFloat64(jobLastSuccess.WithLabelValues(job)), 5)
	require.Equal(t, 3.0, testutil.ToFloat64(jobItemsTotal.WithLabelValues(job, "done")))
	for _, status := range []string{JobSkipped, JobError, JobInterrupted, JobSuccess} {
		require.Equal(t, 1.0, testutil.ToFloat64(jobRunsTotal.WithLabelValues(job, status)), status)
	}
}
