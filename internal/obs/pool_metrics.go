package obs

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// RegisterDBPool exports the use of the Postgres connection pool.
func RegisterDBPool(namespace string, pool *pgxpool.Pool) {
	gauge := func(name, help string, value func(*pgxpool.Stat) float64) prometheus.Collector {
		return prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: namespace, Name: name, Help: help},
			func() float64 { return value(pool.Stat()) })
	}
	prometheus.MustRegister(
		gauge("db_pool_acquired_conns", "Current number of acquired PostgreSQL connections.",
			func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) }),
		gauge("db_pool_idle_conns", "Current number of idle PostgreSQL connections.",
			func(s *pgxpool.Stat) float64 { return float64(s.IdleConns()) }),
		gauge("db_pool_in_use_ratio", "Fraction of PostgreSQL pool connections currently acquired.",
			func(s *pgxpool.Stat) float64 {
				if s.MaxConns() <= 0 {
					return 0
				}
				return float64(s.AcquiredConns()) / float64(s.MaxConns())
			}),
	)
}
