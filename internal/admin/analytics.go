package admin

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// AnalyticsHandler serves the dashboard overview cards and top-product table.
type AnalyticsHandler struct {
	Q dbgen.Querier
	// Cache, when set, keeps the top products of the overview.
	Cache *catalog.Cache
}

type analyticsTopProductDTO struct {
	ProductID string `json:"productId"`
	Title     string `json:"title"`
	Slug      string `json:"slug"`
	UnitsSold int64  `json:"unitsSold"`
	Revenue   int64  `json:"revenue"`
}

type analyticsOverviewDTO struct {
	Range             string                   `json:"range"`
	TotalRevenue      int64                    `json:"totalRevenue"`
	RevenueOrders     int64                    `json:"revenueOrders"`
	TotalOrders       int64                    `json:"totalOrders"`
	TotalCustomers    int64                    `json:"totalCustomers"`
	TotalProducts     int64                    `json:"totalProducts"`
	AverageOrderValue int64                    `json:"averageOrderValue"`
	PendingOrders     int64                    `json:"pendingOrders"`
	PaidOrders        int64                    `json:"paidOrders"`
	ShippedOrders     int64                    `json:"shippedOrders"`
	DeliveredOrders   int64                    `json:"deliveredOrders"`
	CancelledOrders   int64                    `json:"cancelledOrders"`
	ExpiredOrders     int64                    `json:"expiredOrders"`
	TopProducts       []analyticsTopProductDTO `json:"topProducts"`
	// Catalog-ops: products whose stock status is low/out (catalog.StockStatus).
	LowStockProducts   int64 `json:"lowStockProducts"`
	OutOfStockProducts int64 `json:"outOfStockProducts"`
}

// maxRangeDays is a hundred years. The database has no dates for much more.
const maxRangeDays = 36500

// rangeWindow maps a UI range token (7d, 30d, 90d, all) to a [start, end)
// window. The windows are rolling (start = now - N days, UTC), so end is left
// invalid (NULL = unbounded); the handler still passes it to every query so a
// bounded window is honored if one is added.
func rangeWindow(raw string) (string, pgtype.Timestamptz, pgtype.Timestamptz) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		normalized = "30d"
	}
	if normalized == "all" {
		return "all", pgtype.Timestamptz{}, pgtype.Timestamptz{}
	}
	days := 30
	if strings.HasSuffix(normalized, "d") {
		if parsed, err := strconv.Atoi(strings.TrimSuffix(normalized, "d")); err == nil && parsed > 0 && parsed <= maxRangeDays {
			days = parsed
		} else {
			normalized = "30d"
		}
	} else {
		normalized = "30d"
	}
	start := time.Now().UTC().AddDate(0, 0, -days)
	return normalized, pgtype.Timestamptz{Time: start, Valid: true}, pgtype.Timestamptz{}
}

// Overview handles GET /api/v1/admin/analytics/overview.
func (h *AnalyticsHandler) Overview(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	label, startAt, endAt := rangeWindow(r.URL.Query().Get("range"))

	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	stats, err := h.Q.AdminOrderStats(ctx, dbgen.AdminOrderStatsParams{TenantID: tenantID, StartAt: startAt, EndAt: endAt})
	if err != nil {
		common.WriteError(w, r, err, "load order stats")
		return
	}
	customers, err := h.Q.AdminCountCustomers(ctx, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "count customers")
		return
	}
	products, err := h.Q.AdminCountProductsTotal(ctx, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "count products")
		return
	}
	top, err := h.topProducts(ctx, label, dbgen.AdminTopProductsByRevenueParams{
		TenantID:   tenantID,
		StartAt:    startAt,
		EndAt:      endAt,
		LimitValue: 5,
	})
	if err != nil {
		common.WriteError(w, r, err, "load top products")
		return
	}
	stockCounts, err := h.stockStatusCounts(r)
	if err != nil {
		common.WriteError(w, r, err, "count low-stock products")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": analyticsOverviewDTO{
		Range:             label,
		TotalRevenue:      stats.TotalRevenue,
		RevenueOrders:     stats.RevenueOrders,
		TotalOrders:       stats.TotalOrders,
		TotalCustomers:    customers,
		TotalProducts:     products,
		AverageOrderValue: stats.AverageOrderValue,
		PendingOrders:     stats.PendingOrders,
		PaidOrders:        stats.PaidOrders,
		ShippedOrders:     stats.ShippedOrders,
		DeliveredOrders:   stats.DeliveredOrders,
		CancelledOrders:   stats.CancelledOrders,
		ExpiredOrders:     stats.ExpiredOrders,
		TopProducts:       top,

		LowStockProducts:   stockCounts.LowStock,
		OutOfStockProducts: stockCounts.OutOfStock,
	}})
}

// topProducts adds up every order line of the window, which is most of the work of
// the overview, so the result is cached for a moment. The counters are not.
func (h *AnalyticsHandler) topProducts(ctx context.Context, label string, arg dbgen.AdminTopProductsByRevenueParams) ([]analyticsTopProductDTO, error) {
	key := h.Cache.AdminTopProductsKey(uuidString(arg.TenantID), label)
	var top []analyticsTopProductDTO
	if found, err := h.Cache.GetJSON(ctx, key, &top); err == nil && found {
		return top, nil
	}
	rows, err := h.Q.AdminTopProductsByRevenue(ctx, arg)
	if err != nil {
		return nil, err
	}
	top = make([]analyticsTopProductDTO, 0, len(rows))
	for _, row := range rows {
		top = append(top, analyticsTopProductDTO{
			ProductID: uuidString(row.ProductID), Title: row.Title, Slug: row.Slug, UnitsSold: row.UnitsSold, Revenue: row.Revenue,
		})
	}
	_ = h.Cache.SetJSON(ctx, key, top)
	return top, nil
}

// stockStatusCounts counts the tenant's low and out-of-stock products with the
// same classification as the admin product list.
func (h *AnalyticsHandler) stockStatusCounts(r *http.Request) (dbgen.AdminStockStatusCountsRow, error) {
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	threshold, err := catalog.ResolveTenantLowStockThreshold(ctx, h.Q, tenantID)
	if err != nil {
		return dbgen.AdminStockStatusCountsRow{}, err
	}
	return h.Q.AdminStockStatusCounts(ctx, dbgen.AdminStockStatusCountsParams{TenantID: tenantID, DefaultThreshold: threshold})
}
