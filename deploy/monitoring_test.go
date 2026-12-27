package deploy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/noah-isme/backend-toko/internal/obs"

	// These register their metrics when they are loaded.
	_ "github.com/noah-isme/backend-toko/internal/queue"
	_ "github.com/noah-isme/backend-toko/internal/redisclient"
	_ "github.com/noah-isme/backend-toko/internal/resilience"
)

var (
	metricName  = regexp.MustCompile(`fqName: "([^"]+)"`)
	promStrings = regexp.MustCompile(`"[^"]*"|'[^']*'`)
	promLabels  = regexp.MustCompile(`\{[^}]*\}|\b(by|without|on|ignoring)\s*\([^)]*\)|\[[^\]]*\]`)
	promIdent   = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*\s*\(?`)
)

// exported returns the names of all metrics the API and the worker register.
func exported(t *testing.T) map[string]bool {
	t.Helper()
	obs.MustRegisterDomainMetrics("toko", nil)
	obs.NewHTTPMetrics("toko", nil, nil)
	obs.RegisterDBPool("toko", new(pgxpool.Pool))
	registry, ok := prometheus.DefaultRegisterer.(*prometheus.Registry)
	require.True(t, ok)
	names := map[string]bool{}
	descs := make(chan *prometheus.Desc, 1024)
	registry.Describe(descs)
	close(descs)
	for d := range descs {
		names[metricName.FindStringSubmatch(d.String())[1]] = true
	}
	return names
}

// metricsIn returns the metric names a PromQL expression reads.
func metricsIn(expr string) []string {
	expr = promLabels.ReplaceAllString(promStrings.ReplaceAllString(expr, `""`), " ")
	var out []string
	for _, id := range promIdent.FindAllString(expr, -1) {
		if !strings.HasSuffix(id, "(") && strings.Contains(id, "_") { // no function, operator or number suffix
			out = append(out, strings.TrimSpace(id))
		}
	}
	return out
}

func checkExpr(t *testing.T, known map[string]bool, where, expr string) {
	t.Helper()
	names := metricsIn(expr)
	require.NotEmpty(t, names, "%s: no metric found in %q", where, expr)
	for _, name := range names {
		base := name
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			base = strings.TrimSuffix(base, suffix)
		}
		if !known[name] && !known[base] {
			t.Errorf("%s reads %s, which neither the API nor the worker exports", where, name)
		}
	}
}

// Alert rules and dashboards only read metrics that exist. A rule on a metric
// that was renamed never fires and nobody notices.
func TestMonitoringReadsExistingMetrics(t *testing.T) {
	known := exported(t)

	rules, err := filepath.Glob("prometheus/alerts*.yml")
	require.NoError(t, err)
	count := 0
	for _, path := range rules {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		var file struct {
			Groups []struct {
				Rules []struct {
					Alert string
					Expr  string
				}
			}
		}
		require.NoError(t, yaml.Unmarshal(raw, &file), path)
		for _, group := range file.Groups {
			for _, rule := range group.Rules {
				count++
				checkExpr(t, known, path+" "+rule.Alert, rule.Expr)
			}
		}
	}
	require.Greater(t, count, 20)

	dashboards, err := filepath.Glob("grafana/dashboards/*.json")
	require.NoError(t, err)
	require.NotEmpty(t, dashboards)
	for _, path := range dashboards {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		var board struct {
			UID    string
			Panels []struct {
				Title   string
				Targets []struct{ Expr string }
			}
		}
		require.NoError(t, json.Unmarshal(raw, &board), path)
		require.NotEmpty(t, board.UID, path)
		for _, panel := range board.Panels {
			for _, target := range panel.Targets {
				checkExpr(t, known, path+" "+panel.Title, target.Expr)
			}
		}
	}
}

func TestMetricsIn(t *testing.T) {
	require.Equal(t, []string{"toko_a_bucket", "toko_b_total"},
		metricsIn(`histogram_quantile(0.95, sum(rate(toko_a_bucket{route=~"x_y", k='v_w'}[5m])) by (le, some_label)) > 2 and on (job_name) toko_b_total`))
}
