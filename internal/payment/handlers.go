package payment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Handler exposes HTTP endpoints for payment intents and status polling.
type Handler struct {
	Svc               *Service
	Q                 *dbgen.Queries
	Pool              *pgxpool.Pool
	BankName          string
	BankAccountName   string
	BankAccountNumber string
	QRURL             string
}

type intentReq struct {
	OrderID string `json:"orderId"`
	Channel string `json:"channel"`
}

type intentResp struct {
	Provider    string     `json:"provider"`
	Token       string     `json:"token,omitempty"`
	RedirectURL string     `json:"redirectUrl,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
}

// ownOrder loads an order of the signed-in customer in the store of the request.
// Any other order is reported as missing. It writes the error answer when it
// returns false.
func (h *Handler) ownOrder(w http.ResponseWriter, r *http.Request, rawOrderID string) (dbgen.Order, bool) {
	userID, ok := common.UserUUID(r)
	if !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "login required", nil)
		return dbgen.Order{}, false
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "MISSING_TENANT", "tenant is required", nil)
		return dbgen.Order{}, false
	}
	orderID, ok := common.ParseUUID(rawOrderID)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid orderId", nil)
		return dbgen.Order{}, false
	}
	order, err := h.Q.GetOrderByIDForUser(r.Context(), dbgen.GetOrderByIDForUserParams{ID: orderID, UserID: userID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		err = common.ErrNotFound("order not found")
	}
	if err != nil {
		common.WriteError(w, r, err, "load order")
		return dbgen.Order{}, false
	}
	return order, true
}

// Intent creates (or reuses) a payment intent for the authenticated user's order.
func (h *Handler) Intent(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Svc == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "PAYMENT_NOT_CONFIGURED", "payment handler unavailable", nil)
		return
	}
	var req intentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid body", nil)
		return
	}
	req.OrderID = strings.TrimSpace(req.OrderID)
	if req.OrderID == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "orderId is required", nil)
		return
	}
	order, ok := h.ownOrder(w, r, req.OrderID)
	if !ok {
		return
	}
	payment, err := h.Svc.CreateIntent(r.Context(), req.OrderID, order.PricingTotal, req.Channel, h.Svc.CallbackBaseURL)
	if err != nil {
		var appErr *common.AppError
		if !errors.As(err, &appErr) {
			// The provider or the database failed: say so without their text.
			zerolog.Ctx(r.Context()).Error().Err(err).Str("order_id", req.OrderID).Msg("payment intent failed")
			status := http.StatusBadRequest
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				status = http.StatusGatewayTimeout
			}
			common.JSONError(w, status, "INTENT_FAILED", "the payment could not be started, please retry", nil)
			return
		}
		common.WriteError(w, r, err, "create payment intent")
		return
	}
	resp := intentResp{
		Provider:    payment.Provider.String,
		Token:       payment.IntentToken.String,
		RedirectURL: payment.RedirectUrl.String,
	}
	if payment.ExpiresAt.Valid {
		t := payment.ExpiresAt.Time
		resp.ExpiresAt = &t
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": resp})
}

// Status reports the consolidated payment status for an order belonging to the authenticated user.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Svc == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "PAYMENT_NOT_CONFIGURED", "payment handler unavailable", nil)
		return
	}
	order, ok := h.ownOrder(w, r, chi.URLParam(r, "orderId"))
	if !ok {
		return
	}
	status, err := h.Svc.ConsolidatedStatus(r.Context(), cart.UUIDString(order.ID))
	if err != nil {
		common.WriteCodedError(w, r, err, "STATUS_ERROR", "load payment status")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]string{"status": status}})
}

// Instructions returns merchant-configured payment guidance for an order.
func (h *Handler) Instructions(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil || h.Pool == nil {
		common.JSONError(w, http.StatusInternalServerError, "PAYMENT_NOT_CONFIGURED", "payment handler unavailable", nil)
		return
	}
	order, ok := h.ownOrder(w, r, chi.URLParam(r, "orderId"))
	if !ok {
		return
	}
	var channel, provider string
	_ = h.Pool.QueryRow(r.Context(), `SELECT COALESCE(channel,''),COALESCE(provider,'') FROM payments WHERE order_id=$1 AND tenant_id=$2 ORDER BY created_at DESC LIMIT 1`, order.ID, order.TenantID).Scan(&channel, &provider)
	steps := []string{"Gunakan detail pembayaran di bawah ini dan bayar tepat sesuai total pesanan.", "Simpan bukti pembayaran setelah transaksi berhasil.", "Unggah bukti pembayaran di halaman ini agar tim kami dapat memverifikasinya."}
	if channel == "snap" {
		steps = []string{"Klik tombol Lanjut ke Pembayaran untuk memilih bank, e-wallet, atau kartu.", "Selesaikan pembayaran di halaman penyedia pembayaran.", "Jika membayar di luar halaman gateway, unggah bukti pembayaran di bawah ini."}
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"provider": provider, "channel": channel, "steps": steps, "bank": map[string]any{"name": h.BankName, "accountName": h.BankAccountName, "accountNumber": h.BankAccountNumber}, "qrUrl": h.QRURL}})
}

// UploadProof stores a payment proof privately against the authenticated order.
func (h *Handler) UploadProof(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil || h.Pool == nil {
		common.JSONError(w, 500, "PAYMENT_NOT_CONFIGURED", "payment handler unavailable", nil)
		return
	}
	order, ok := h.ownOrder(w, r, chi.URLParam(r, "orderId"))
	if !ok {
		return
	}
	// A proof keeps an order from expiring for the proof hold window, so it is
	// only accepted while the order can still be paid.
	if order.Status != dbgen.OrderStatusPENDINGPAYMENT {
		common.JSONError(w, http.StatusConflict, "INVALID_STATE", "payment proof can only be uploaded for pending orders", nil)
		return
	}
	if err := r.ParseMultipartForm(5 << 20); err != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "payment proof must be a file up to 5MB", nil)
		return
	}
	file, header, err := r.FormFile("proof")
	if err != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "proof file is required", nil)
		return
	}
	content, err := io.ReadAll(io.LimitReader(file, 5<<20+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil || len(content) > 5<<20 {
		common.JSONError(w, 400, "BAD_REQUEST", "payment proof must be a file up to 5MB", nil)
		return
	}
	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	// Insert under the order row lock, re-checking the status, so a proof can
	// never land on an order the checkout-expiry job is expiring right now.
	var proofID pgtype.UUID
	stillPending := true
	err = pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(r.Context(), `SELECT status::text FROM orders WHERE id = $1 FOR UPDATE`, order.ID).Scan(&status); err != nil {
			return err
		}
		if status != string(dbgen.OrderStatusPENDINGPAYMENT) {
			stillPending = false
			return nil
		}
		return tx.QueryRow(r.Context(), `INSERT INTO payment_proofs(order_id,user_id,filename,content_type,content) VALUES($1,$2,$3,$4,$5) RETURNING id`, order.ID, order.UserID, header.Filename, contentType, content).Scan(&proofID)
	})
	if err != nil {
		common.WriteError(w, r, err, "store payment proof")
		return
	}
	if !stillPending {
		common.JSONError(w, http.StatusConflict, "INVALID_STATE", "payment proof can only be uploaded for pending orders", nil)
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": cart.UUIDString(proofID), "orderId": cart.UUIDString(order.ID), "filename": header.Filename}})
}
