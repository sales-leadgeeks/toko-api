package campaign_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func (e *itest) fetch(path string) map[string]any {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Tenant-ID", e.tenA)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(e.t, http.StatusOK, rec.Code, rec.Body.String())
	var body map[string]any
	require.NoError(e.t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

// A sale starts and ends by its times: nobody changes its status.
func TestIntegrationSalesFollowTheirSchedule(t *testing.T) {
	e := newITest(t)
	hour := time.Hour
	phases := map[string]string{}
	for name, tc := range map[string]struct {
		status     string
		start, end time.Duration
		phase      string
	}{
		"soon":     {"SCHEDULED", hour, 2 * hour, "upcoming"},
		"started":  {"SCHEDULED", -hour, hour, "live"},
		"running":  {"ACTIVE", -hour, hour, "live"},
		"over":     {"ACTIVE", -2 * hour, -hour, "ended"},
		"stopped":  {"ENDED", -hour, hour, "ended"},
		"draft":    {"DRAFT", -hour, hour, "draft"},
		"announce": {"ACTIVE", hour, 2 * hour, "upcoming"},
	} {
		id, _ := e.seedCampaign(e.tenA, e.products[0], e.products[1])
		_, err := e.pool.Exec(context.Background(), `UPDATE flash_sale_campaigns SET name=$2, status=$3, starts_at=$4, ends_at=$5 WHERE id=$1`,
			id, name, tc.status, time.Now().Add(tc.start), time.Now().Add(tc.end))
		require.NoError(t, err)
		phases[name] = tc.phase
	}
	byName := func(body map[string]any) map[string]string {
		out := map[string]string{}
		for _, item := range body["data"].([]any) {
			c := item.(map[string]any)
			require.Len(t, c["items"], 2)
			out[c["name"].(string)] = c["phase"].(string)
		}
		return out
	}
	require.Equal(t, phases, byName(e.fetch("/admin/flash-sales")))

	public := e.fetch("/flash-sales")
	require.Equal(t, map[string]string{"soon": "upcoming", "started": "live", "running": "live", "announce": "upcoming"}, byName(public))
	serverTime, err := time.Parse(time.RFC3339, public["meta"].(map[string]any)["serverTime"].(string))
	require.NoError(t, err)
	require.WithinDuration(t, time.Now(), serverTime, time.Minute)

	// A page counts sales, not their products.
	seen := map[string]bool{}
	for _, page := range []string{"1", "2", "3"} {
		for name := range byName(e.fetch("/admin/flash-sales?limit=3&page=" + page)) {
			seen[name] = true
		}
	}
	require.Len(t, seen, len(phases))
}
