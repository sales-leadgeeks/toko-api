package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/security"
)

const (
	proofMaxBytes    = 5 << 20
	proofMaxPerOrder = 10
	proofMaxPerDay   = 20 // of one customer; the files are kept in the database
	proofMaxNameLen  = 200
	// proofRoutePath is where cmd/api mounts ProofHandler.Upload.
	proofRoutePath = "/api/v1/payments/{orderId}/proof"
)

// ProofBodyLimit lets the upload of a proof pass the smaller general limit.
func ProofBodyLimit() security.BodyLimitOverride {
	return security.BodyLimitOverride{Method: http.MethodPost, Path: proofRoutePath, Max: proofMaxBytes + 64<<10}
}

// ProofHandler stores transfer proofs of customers and shows them to staff.
type ProofHandler struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
}

// Upload handles POST /payments/{orderId}/proof.
func (h *ProofHandler) Upload(w http.ResponseWriter, r *http.Request) {
	id, file, err := h.upload(r)
	if err != nil {
		common.WriteError(w, r, err, "store payment proof")
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
		"id": id.String(), "orderId": chi.URLParam(r, "orderId"), "filename": file.name,
	}})
}

func (h *ProofHandler) upload(r *http.Request) (id pgtype.UUID, file proofFile, err error) {
	userID, ok := common.UserUUID(r)
	if !ok {
		return id, file, common.ErrUnauthorized()
	}
	tenantID, orderID, err := orderOfStore(r, "orderId")
	if err != nil {
		return id, file, err
	}
	ctx := r.Context()
	// Before the file is read; the state is checked again below.
	order := dbgen.GetOrderByIDForUserParams{ID: orderID, UserID: userID, TenantID: tenantID}
	if _, err := h.Q.GetOrderByIDForUser(ctx, order); errors.Is(err, pgx.ErrNoRows) {
		return id, file, common.ErrNotFound("order not found")
	} else if err != nil {
		return id, file, fmt.Errorf("load order: %w", err)
	}
	if file, err = readProof(r); err != nil {
		return id, file, err
	}
	// The order row stays locked, so a proof never lands on an order that is
	// expiring at this moment, and the count holds.
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		q := h.Q.WithTx(tx)
		status, err := q.LockOrderForProof(ctx, dbgen.LockOrderForProofParams{OrderID: orderID, TenantID: tenantID, UserID: userID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return common.ErrNotFound("order not found")
		case err != nil:
			return err
		case status != dbgen.OrderStatusPENDINGPAYMENT:
			return common.NewAppError("INVALID_STATE", "payment proof can only be uploaded for pending orders", http.StatusConflict, nil)
		}
		proofs, err := q.CountPaymentProofs(ctx, orderID)
		if err != nil {
			return err
		}
		if proofs >= proofMaxPerOrder {
			return common.NewAppError("PROOF_LIMIT_REACHED", "no more payment proofs can be added to this order", http.StatusConflict, nil)
		}
		today, err := q.CountRecentProofs(ctx, userID)
		if err != nil {
			return err
		}
		if today >= proofMaxPerDay {
			return common.NewAppError("PROOF_LIMIT_REACHED", "no more payment proofs can be added today", http.StatusConflict, nil)
		}
		if proofs == 0 {
			// The order keeps its stock until somebody looks at the proof.
			if err := notifyOfProof(ctx, q, tenantID, orderID); err != nil {
				return err
			}
		}
		id, err = q.CreatePaymentProof(ctx, dbgen.CreatePaymentProofParams{
			OrderID: orderID, UserID: userID, Filename: file.name, ContentType: file.contentType, Content: file.content,
		})
		return err
	})
	return id, file, err
}

// ProofUploadedType is the notification staff get for the first proof of an order.
const ProofUploadedType = "payment.proof_uploaded"

func notifyOfProof(ctx context.Context, q *dbgen.Queries, tenantID, orderID pgtype.UUID) error {
	number, err := q.GetOrderNumber(ctx, orderID)
	if err != nil {
		return fmt.Errorf("load order number: %w", err)
	}
	data, err := json.Marshal(map[string]any{rbac.StaffOrderKey: orderID.String(), "orderNumber": number.String})
	if err != nil {
		return err
	}
	if _, err := q.NotifyStaff(ctx, dbgen.NotifyStaffParams{
		Type: ProofUploadedType, Title: "Bukti transfer masuk", Body: "Pesanan " + number.String + " menunggu konfirmasi pembayaran.",
		Data: data, TenantID: tenantID, Roles: rbac.RolesWith(rbac.PermRefundsWrite),
	}); err != nil {
		return fmt.Errorf("notify staff: %w", err)
	}
	return nil
}

type proofFile struct {
	name, contentType string
	content           []byte
}

func readProof(r *http.Request) (proofFile, error) {
	tooLarge := common.NewAppError("BAD_REQUEST", "payment proof must be a file up to 5MB", http.StatusBadRequest, nil)
	if err := r.ParseMultipartForm(proofMaxBytes + 64<<10); err != nil {
		return proofFile{}, tooLarge
	}
	upload, header, err := r.FormFile("proof")
	if err != nil {
		return proofFile{}, common.NewAppError("BAD_REQUEST", "proof file is required", http.StatusBadRequest, nil)
	}
	defer upload.Close() //nolint:errcheck // it was only read
	content, err := io.ReadAll(io.LimitReader(upload, proofMaxBytes+1))
	if err != nil || len(content) > proofMaxBytes {
		return proofFile{}, tooLarge
	}
	contentType, ok := proofType(content)
	if !ok {
		return proofFile{}, common.NewAppError("UNSUPPORTED_MEDIA_TYPE", "payment proof must be an image or a PDF", http.StatusUnsupportedMediaType, nil)
	}
	return proofFile{name: cleanFilename(header.Filename), contentType: contentType, content: content}, nil
}

// proofType tells from the content, not from what the client says, whether a
// file is an image or a PDF.
func proofType(content []byte) (string, bool) {
	if len(content) >= 12 && string(content[4:8]) == "ftyp" { // photos of recent phones
		switch string(content[8:12]) {
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
			return "image/heic", true
		}
	}
	switch detected := http.DetectContentType(content); detected {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "application/pdf":
		return detected, true
	default:
		return "application/octet-stream", false
	}
}

func cleanFilename(name string) string {
	name = path.Base(strings.ReplaceAll(strings.ToValidUTF8(name, ""), `\`, "/"))
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
	for utf8.RuneCountInString(name) > proofMaxNameLen {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if name == "" || name == "." || name == ".." || name == "/" {
		return "proof"
	}
	return name
}

type proofView struct {
	ID          string    `json:"id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"contentType"`
	Size        int32     `json:"size"`
	CreatedAt   time.Time `json:"createdAt"`
}

// AdminList handles GET /admin/orders/{id}/payment-proofs.
func (h *ProofHandler) AdminList(w http.ResponseWriter, r *http.Request) {
	tenantID, orderID, err := orderOfStore(r, "id")
	var rows []dbgen.ListPaymentProofsRow
	if err == nil {
		rows, err = h.Q.ListPaymentProofs(r.Context(), dbgen.ListPaymentProofsParams{OrderID: orderID, TenantID: tenantID})
	}
	if err == nil && len(rows) == 0 {
		err = common.ErrNotFound("order not found")
	}
	if err != nil {
		common.WriteError(w, r, err, "list payment proofs")
		return
	}
	proofs := make([]proofView, 0, len(rows))
	for _, row := range rows {
		if row.ID.Valid {
			proofs = append(proofs, proofView{row.ID.String(), row.Filename.String, row.ContentType.String, row.Size, row.CreatedAt.Time.UTC()})
		}
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": proofs})
}

// AdminDownload handles GET /admin/orders/{id}/payment-proofs/{proofId}.
func (h *ProofHandler) AdminDownload(w http.ResponseWriter, r *http.Request) {
	tenantID, orderID, err := orderOfStore(r, "id")
	var proof dbgen.GetPaymentProofRow
	if err == nil {
		proofID, _ := common.ParseUUID(chi.URLParam(r, "proofId")) // not a UUID: no such proof
		proof, err = h.Q.GetPaymentProof(r.Context(), dbgen.GetPaymentProofParams{ProofID: proofID, OrderID: orderID, TenantID: tenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			err = common.ErrNotFound("payment proof not found")
		}
	}
	if err != nil {
		common.WriteError(w, r, err, "read payment proof")
		return
	}
	// Older rows hold the type the client named, so look at the content again.
	contentType, _ := proofType(proof.Content)
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": cleanFilename(proof.Filename)}))
	header.Set("Content-Length", strconv.Itoa(len(proof.Content)))
	header.Set("Cache-Control", "private, no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(proof.Content)
}

// orderOfStore reads the store and the order of a request.
func orderOfStore(r *http.Request, param string) (tenantID, orderID pgtype.UUID, err error) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return tenantID, orderID, common.ErrMissingTenant()
	}
	if orderID, ok = common.ParseUUID(chi.URLParam(r, param)); !ok {
		return tenantID, orderID, common.NewAppError("BAD_REQUEST", "invalid order id", http.StatusBadRequest, nil)
	}
	return tenantID, orderID, nil
}
