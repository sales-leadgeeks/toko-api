package recommendations

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

const (
	// GuestViewRetention and CustomerViewRetention are how long a view is kept
	// after the last visit to the product (docs/ops/DATA_PROTECTION.md).
	GuestViewRetention    = 30 * 24 * time.Hour
	CustomerViewRetention = 180 * 24 * time.Hour
	// viewsPerVisitor is how many products are remembered of one visitor. It also
	// bounds the pairs one visitor counts in.
	viewsPerVisitor = 50
)

// Views stores which products visitors look at.
type Views struct {
	Q *dbgen.Queries
	// VisitorKey keys the hash a guest is stored under.
	VisitorKey []byte
	Consent    Consent
}

// Record handles POST /events/product-view. The answer does not tell whether the
// view was stored.
func (v *Views) Record(w http.ResponseWriter, r *http.Request) {
	if err := v.record(r); err != nil {
		common.WriteError(w, r, err, "record the product view")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (v *Views) record(r *http.Request) error {
	var req struct {
		ProductID string `json:"productId"`
		AnonID    string `json:"anonId"`
	}
	if err := common.DecodeJSON(r, &req); err != nil {
		return err
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return common.ErrMissingTenant()
	}
	product, ok := common.ParseUUID(req.ProductID)
	if !ok {
		return common.ErrValidation("productId", "productId must be the id of a product")
	}
	// The choice of a customer is in the account, so an anonId does not make their
	// view one of a guest.
	guest, err := common.GuestID(r, req.AnonID)
	if err != nil {
		return err
	}
	viewer, result := "guest", obs.ViewNoVisitor
	if user, signedIn := common.UserUUID(r); signedIn {
		viewer = "customer"
		result, err = v.recordCustomer(r.Context(), tenantID, product, user)
	} else if guest != "" {
		result, err = v.recordGuest(r.Context(), tenantID, product, guest)
	}
	if err != nil {
		return err
	}
	obs.IncProductView(viewer, result)
	return nil
}

func (v *Views) recordCustomer(ctx context.Context, tenantID, product, user pgtype.UUID) (string, error) {
	allowed, err := v.Consent(ctx, user)
	if err != nil {
		return "", fmt.Errorf("read consent: %w", err)
	}
	if !allowed {
		return obs.ViewNoConsent, nil
	}
	stored, err := v.Q.RecordCustomerView(ctx, dbgen.RecordCustomerViewParams{TenantID: tenantID, UserID: user, ProductID: product})
	if err != nil || stored == 0 {
		return notStored(err)
	}
	if err := v.Q.TrimCustomerViews(ctx, dbgen.TrimCustomerViewsParams{TenantID: tenantID, UserID: user, Keep: viewsPerVisitor}); err != nil {
		return "", fmt.Errorf("trim customer views: %w", err)
	}
	return obs.ViewStored, nil
}

func (v *Views) recordGuest(ctx context.Context, tenantID, product pgtype.UUID, anonID string) (string, error) {
	mac := hmac.New(sha256.New, v.VisitorKey)
	_, _ = mac.Write(append(tenantID.Bytes[:], anonID...))
	visitor := hex.EncodeToString(mac.Sum(nil)[:16])
	stored, err := v.Q.RecordGuestView(ctx, dbgen.RecordGuestViewParams{TenantID: tenantID, Visitor: visitor, ProductID: product})
	if err != nil || stored == 0 {
		return notStored(err)
	}
	if err := v.Q.TrimGuestViews(ctx, dbgen.TrimGuestViewsParams{TenantID: tenantID, Visitor: visitor, Keep: viewsPerVisitor}); err != nil {
		return "", fmt.Errorf("trim guest views: %w", err)
	}
	return obs.ViewStored, nil
}

// notStored explains a view that was not stored: the product is unknown, or was
// deleted at this moment.
func notStored(err error) (string, error) {
	if err != nil && pgCode(err) != codeForeignKey {
		return "", fmt.Errorf("store view: %w", err)
	}
	return obs.ViewUnknownProduct, nil
}

// SQLSTATE codes of a statement that met a change made at the same time.
const (
	codeForeignKey  = "23503"
	codeLockTimeout = "55P03"
	codeDeadlock    = "40P01"
)

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}
