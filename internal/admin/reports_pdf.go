package admin

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-pdf/fpdf"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/money"
)

const (
	pdfMargin     = 15.0
	pdfWidth      = 210.0 - 2*pdfMargin // A4 portrait
	pdfRowHeight  = 6.0
	pdfMaxRows    = 1000
	pdfDateLayout = "02/01/2006"
)

// pdfColumn is one column of a report table; widths add up to pdfWidth.
type pdfColumn struct {
	title string
	width float64
	align string
}

// pdfReport is a report as a printed table.
type pdfReport struct {
	name, title string
	summary     [][2]string
	columns     []pdfColumn
	rows        [][]string
	more        bool // rows were left out
}

func rupiah(v int64) string { return money.Format("IDR", v) }

func percent(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

// writePDF sends a report as an attachment. It is built in memory, so a failure
// is still an error answer.
func (h *ReportsHandler) writePDF(w http.ResponseWriter, r *http.Request, s reportScope, report pdfReport) {
	body, err := renderReport(s, report, h.now())
	if err != nil {
		common.WriteError(w, r, err, "render the report")
		return
	}
	header := w.Header()
	header.Set("Content-Type", "application/pdf")
	header.Set("Content-Disposition", `attachment; filename="`+reportFilename(report.name, s, "pdf")+`"`)
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func renderReport(s reportScope, report pdfReport, now time.Time) (out []byte, err error) {
	defer func() { // one odd character in a title must not end the process
		if p := recover(); p != nil {
			out, err = nil, fmt.Errorf("report pdf: %v", p)
		}
	}()
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	pdf.SetAutoPageBreak(true, pdfMargin+5)
	text := pdf.UnicodeTranslatorFromDescriptor("")
	pdf.SetTitle(text(report.title), false)
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-pdfMargin)
		pdf.SetFont("Helvetica", "", 8)
		pdf.CellFormat(0, 4, text(fmt.Sprintf("Dibuat %s - Halaman %d/{nb}", now.In(s.loc).Format(pdfDateLayout+" 15:04"), pdf.PageNo())), "", 0, "C", false, 0, "")
	})
	pdf.AddPage()
	pdf.SetFont("Helvetica", "B", 16)
	pdf.CellFormat(0, 9, text(report.title), "", 1, "L", false, 0, "")
	pdf.SetFont("Helvetica", "", 10)
	last := s.to.In(s.loc).Add(-time.Nanosecond) // the range ends before "to"
	pdf.CellFormat(0, 6, text(fmt.Sprintf("Periode %s - %s (%s)", s.from.In(s.loc).Format(pdfDateLayout), last.Format(pdfDateLayout), s.loc)), "", 1, "L", false, 0, "")
	pdf.Ln(3)
	for _, line := range report.summary {
		pdf.SetFont("Helvetica", "", 10)
		pdf.CellFormat(60, pdfRowHeight, text(line[0]), "", 0, "L", false, 0, "")
		pdf.SetFont("Helvetica", "B", 10)
		pdf.CellFormat(60, pdfRowHeight, text(line[1]), "", 1, "L", false, 0, "")
	}
	if len(report.columns) > 0 {
		pdf.Ln(3)
		writeTable(pdf, text, report)
	}
	if report.more {
		pdf.Ln(2)
		pdf.SetFont("Helvetica", "I", 9)
		pdf.MultiCell(0, 5, text(fmt.Sprintf("Hanya %d baris pertama. Ekspor CSV berisi semua baris.", len(report.rows))), "", "L", false)
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("report pdf: %w", err)
	}
	return buf.Bytes(), nil
}

func writeTable(pdf *fpdf.Fpdf, text func(string) string, report pdfReport) {
	head := func() {
		pdf.SetFont("Helvetica", "B", 9)
		pdf.SetFillColor(240, 240, 240)
		for _, c := range report.columns {
			pdf.CellFormat(c.width, pdfRowHeight+1, text(c.title), "B", 0, c.align, true, 0, "")
		}
		pdf.Ln(-1)
		pdf.SetFont("Helvetica", "", 9)
	}
	head()
	if len(report.rows) == 0 {
		pdf.CellFormat(0, pdfRowHeight+2, text("Tidak ada data pada periode ini."), "", 1, "L", false, 0, "")
	}
	_, height := pdf.GetPageSize()
	for _, row := range report.rows {
		if pdf.GetY()+pdfRowHeight > height-pdfMargin-5 {
			pdf.AddPage()
			head()
		}
		for i, c := range report.columns {
			pdf.CellFormat(c.width, pdfRowHeight, fit(pdf, text(row[i]), c.width-2), "B", 0, c.align, false, 0, "")
		}
		pdf.Ln(-1)
	}
}

// fit shortens a text (one byte per character by now) to a column.
func fit(pdf *fpdf.Fpdf, value string, width float64) string {
	if pdf.GetStringWidth(value) <= width {
		return value
	}
	for value != "" && pdf.GetStringWidth(value+"...") > width {
		value = value[:len(value)-1]
	}
	return value + "..."
}

func categoryPDF(report categoryReportDTO) pdfReport {
	out := pdfReport{
		name: "sales-by-category", title: "Penjualan per kategori",
		summary: [][2]string{{"Pendapatan", rupiah(report.TotalRevenue)}, {"Produk terjual", csvInt(report.TotalUnits)}},
		columns: []pdfColumn{{"Kategori", 70, "L"}, {"Terjual", 25, "R"}, {"Pesanan", 25, "R"}, {"Pendapatan", 35, "R"}, {"Porsi", 25, "R"}},
	}
	for _, row := range report.Rows {
		out.rows = append(out.rows, []string{row.CategoryName, csvInt(row.UnitsSold), csvInt(row.Orders), rupiah(row.Revenue), percent(row.Share)})
	}
	return out
}

func (h *ReportsHandler) productPDF(r *http.Request, s reportScope, categoryID pgtype.UUID) (pdfReport, error) {
	out := pdfReport{
		name: "sales-by-product", title: "Penjualan per produk",
		columns: []pdfColumn{{"Produk", 75, "L"}, {"Kategori", 35, "L"}, {"Terjual", 18, "R"}, {"Pesanan", 18, "R"}, {"Pendapatan", 34, "R"}},
	}
	rows, err := h.Q.AdminReportSalesByProduct(r.Context(), dbgen.AdminReportSalesByProductParams{
		TenantID: s.tenantID, StartAt: s.start(), EndAt: s.end(), CategoryID: categoryID, LimitValue: pdfMaxRows + 1,
	})
	if err != nil {
		return out, err
	}
	if out.more = len(rows) > pdfMaxRows; out.more {
		rows = rows[:pdfMaxRows]
	}
	for _, row := range rows {
		out.rows = append(out.rows, []string{row.Title, row.CategoryName, csvInt(row.UnitsSold), csvInt(row.Orders), rupiah(row.Revenue)})
	}
	return out, nil
}

func conversionPDF(c conversionReportDTO) pdfReport {
	return pdfReport{name: "conversion", title: "Konversi", summary: [][2]string{
		{"Keranjang dibuat", csvInt(c.CartsCreated)},
		{"Checkout dimulai", csvInt(c.CheckoutsStarted)},
		{"Pesanan dibayar", csvInt(c.PaidOrders)},
		{"Pesanan menunggu pembayaran", csvInt(c.PendingOrders)},
		{"Pesanan dibatalkan", csvInt(c.CancelledOrders)},
		{"Pesanan kedaluwarsa", csvInt(c.ExpiredOrders)},
		{"Pesanan dikembalikan dananya", csvInt(c.RefundedOrders)},
		{"Pendapatan", rupiah(c.PaidRevenue)},
		{"Dana dikembalikan", rupiah(c.RefundedAmount)},
		{"Keranjang ke checkout", percent(c.CheckoutRate)},
		{"Checkout ke pembayaran", percent(c.PaymentRate)},
		{"Keranjang ke pembayaran", percent(c.ConversionRate)},
	}}
}

func customersPDF(report customersReportDTO) pdfReport {
	out := pdfReport{
		name: "customers", title: "Pelanggan",
		summary: [][2]string{
			{"Pelanggan baru", csvInt(report.NewCustomers)},
			{"Pelanggan kembali", csvInt(report.ReturningCustomers)},
			{"Tingkat pembelian ulang", percent(report.RepeatRate)},
			{"Pendapatan pelanggan baru", rupiah(report.RevenueFromNew)},
			{"Pendapatan pelanggan kembali", rupiah(report.RevenueFromReturning)},
		},
		columns: []pdfColumn{{"Tanggal", 36, "L"}, {"Baru", 32, "R"}, {"Kembali", 32, "R"}, {"Pesanan", 36, "R"}, {"Pendapatan", 44, "R"}},
	}
	for _, day := range report.Daily {
		out.rows = append(out.rows, []string{day.Day, csvInt(day.NewCustomers), csvInt(day.ReturningCustomers), csvInt(day.Orders), rupiah(day.Revenue)})
	}
	return out
}
