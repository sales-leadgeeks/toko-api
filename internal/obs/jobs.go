package obs

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Outcomes of one run of a periodic job.
const (
	JobSuccess = "success"
	JobError   = "error"
	// JobSkipped: another replica holds the job's lock.
	JobSkipped = "skipped"
	// JobInterrupted: the process is stopping; the next one repeats the run.
	JobInterrupted = "interrupted"
)

// JobItemsErrors is the action counting items a job could not handle in a run
// that went on with the others.
const JobItemsErrors = "errors"

var (
	jobRunsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "worker_job_runs_total",
			Help: "Periodic job runs grouped by outcome (success, error, skipped, interrupted)",
		},
		[]string{"job", "status"},
	)
	jobDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "worker_job_duration_seconds",
			Help:    "Duration of periodic job runs that were not skipped",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
		},
		[]string{"job"},
	)
	jobLastSuccess = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "worker_job_last_success_timestamp_seconds",
			Help: "Unix time of the last successful run of a periodic job in this process, 0 before the first",
		},
		[]string{"job"},
	)
	jobInterval = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "worker_job_interval_seconds",
			Help: "Configured interval of a periodic job; the series exists only while the job is switched on",
		},
		[]string{"job"},
	)
	databaseSize = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "toko_database_size_bytes",
		Help: "Size of the database on disk, measured by the job housekeeping",
	})
	jobItemsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "worker_job_items_total",
			Help: "Items handled by periodic jobs grouped by action",
		},
		[]string{"job", "action"},
	)
)

func init() {
	prometheus.MustRegister(jobRunsTotal, jobDuration, jobLastSuccess, jobInterval, jobItemsTotal, databaseSize)
}

// JobStarted announces a periodic job before its first run. A job that never
// succeeds is then visible too: its last success stays 0.
func JobStarted(name string, interval time.Duration) {
	jobInterval.WithLabelValues(name).Set(interval.Seconds())
	jobLastSuccess.WithLabelValues(name).Set(0)
	jobItemsTotal.WithLabelValues(name, JobItemsErrors).Add(0)
}

// JobRun records one run of a periodic job: its outcome, how long it took and
// how many items it handled per action.
func JobRun(name, status string, took time.Duration, items map[string]int) {
	jobRunsTotal.WithLabelValues(name, status).Inc()
	if status == JobSkipped {
		return
	}
	jobDuration.WithLabelValues(name).Observe(took.Seconds())
	for action, n := range items {
		if n > 0 {
			jobItemsTotal.WithLabelValues(name, action).Add(float64(n))
		}
	}
	if status == JobSuccess {
		jobLastSuccess.WithLabelValues(name).Set(float64(time.Now().Unix()))
	}
}

// SetDatabaseSize reports how much disk space the database takes.
func SetDatabaseSize(bytes int64) { databaseSize.Set(float64(bytes)) }
