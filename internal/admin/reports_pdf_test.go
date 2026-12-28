package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReportPDF(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	require.NoError(t, err)
	s := reportScope{loc: jakarta, from: time.Date(2026, 12, 1, 0, 0, 0, 0, jakarta), to: time.Date(2027, 1, 1, 0, 0, 0, 0, jakarta)}
	h := &ReportsHandler{Now: func() time.Time { return s.to }}
	long := categoryReportDTO{TotalRevenue: 1}
	for range 200 {
		long.Rows = append(long.Rows, categoryReportRowDTO{CategoryName: strings.Repeat("Sepatu \u00e9 \u4f60 \U0001f45f", 20), Revenue: 1})
	}
	for name, report := range map[string]pdfReport{
		"empty": categoryPDF(categoryReportDTO{}), "long": categoryPDF(long),
		"conversion": conversionPDF(conversionReportDTO{PaidOrders: 3}), "customers": customersPDF(customersReportDTO{Daily: []customersDayDTO{{Day: "2026-12-01"}}}),
	} {
		var width float64
		for _, c := range report.columns {
			width += c.width
		}
		require.Contains(t, []float64{0, pdfWidth}, width, name)
		rec := httptest.NewRecorder()
		h.writePDF(rec, httptest.NewRequest(http.MethodGet, "/", nil), s, report)
		require.Equal(t, http.StatusOK, rec.Code, name)
		require.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="`+report.name+`_2026-12-01_2027-01-01.pdf"`, rec.Header().Get("Content-Disposition"))
		require.True(t, bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF-")), name)
		require.True(t, bytes.HasSuffix(bytes.TrimSpace(rec.Body.Bytes()), []byte("%%EOF")), name)
	}
}
