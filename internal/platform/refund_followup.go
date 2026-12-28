package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/cart"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/rbac"
)

// RefundFailedType is the notification staff get when a gateway gives a refund up.
const RefundFailedType = "refund.failed"

const (
	refundFollowUpBatch  = 50
	refundFollowUpDays   = 60 // a gateway has decided long before
	refundLookupDeadline = 15 * time.Second
)

// RefundFollowUp asks the gateways about refunds they accepted but had not paid out. Such
// a refund is recorded as done at once; when it fails later, the return is open again and
// staff are told.
type RefundFollowUp struct {
	Pool      *pgxpool.Pool
	Providers map[string]payment.Provider
	Logger    *zerolog.Logger
}

// RefundCounts is what one run did.
type RefundCounts struct{ Checked, Paid, Failed, Unknown int }

// Run looks every open refund up once, those that waited longest first.
func (f *RefundFollowUp) Run(ctx context.Context) (RefundCounts, error) {
	var counts RefundCounts
	var failed []error
	rows, err := f.Pool.Query(ctx, `SELECT f.id, f.tenant_id, f.return_id, f.order_id, f.payment_id, f.provider, f.amount, f.attempt, COALESCE(f.reason,''),
	        COALESCE(p.intent_token,''), COALESCE(p.provider_reference,'')
	   FROM refunds f JOIN payments p ON p.id = f.payment_id
	  WHERE f.status = 'PENDING' AND f.settled_at > now() - make_interval(days => $1) AND f.provider <> $2
	  ORDER BY f.updated_at LIMIT $3`, refundFollowUpDays, manualRefund, refundFollowUpBatch)
	if err != nil {
		return counts, fmt.Errorf("list open refunds: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (att refundAttempt, err error) {
		err = row.Scan(&att.refundID, &att.tenantID, &att.returnID, &att.orderID, &att.paymentID, &att.provider, &att.amount, &att.attempt, &att.reason,
			&att.paymentRef, &att.providerOrder)
		return att, err
	})
	if err != nil {
		return counts, fmt.Errorf("list open refunds: %w", err)
	}
	for _, att := range open {
		if ctx.Err() != nil {
			return counts, ctx.Err()
		}
		counts.Checked++
		if err := f.follow(ctx, att, &counts); err != nil {
			// The others must not wait for it, nor stand behind it in the next run.
			failed = append(failed, fmt.Errorf("follow refund %s: %w", cart.UUIDString(att.refundID), err))
			if _, err := f.Pool.Exec(ctx, `UPDATE refunds SET updated_at=now() WHERE id=$1`, att.refundID); err != nil {
				failed = append(failed, err)
			}
		}
	}
	return counts, errors.Join(failed...)
}

func (f *RefundFollowUp) follow(ctx context.Context, att refundAttempt, counts *RefundCounts) error {
	status := payment.RefundStatusPending
	if gateway, ok := f.Providers[strings.ToLower(att.provider)].(payment.RefundLookupProvider); ok {
		lookupCtx, cancel := context.WithTimeout(ctx, refundLookupDeadline)
		res, found, err := gateway.LookupRefund(lookupCtx, att.request())
		cancel()
		switch {
		case found && payment.IsDefiniteRefundFailure(err):
			counts.Failed++
			return f.reopen(ctx, att, err)
		case found && err == nil:
			status = res.Status
		default:
			counts.Unknown++
			f.Logger.Warn().Err(err).Str("refund_id", cart.UUIDString(att.refundID)).Str("provider", att.provider).Msg("refund follow-up: the gateway did not tell")
		}
	}
	if status == payment.RefundStatusSucceeded {
		counts.Paid++
	}
	// Also without news: the refunds that wait longest are next in the following run.
	_, err := f.Pool.Exec(ctx, `UPDATE refunds SET status=$3, updated_at=now() WHERE id=$1 AND attempt=$2 AND status='PENDING' AND settled_at IS NOT NULL`, att.refundID, att.attempt, status)
	return err
}

// reopen takes back what finalizeRefund recorded, with the same order of locks.
func (f *RefundFollowUp) reopen(ctx context.Context, att refundAttempt, reason error) error {
	code := payment.RefundErrorCode(reason)
	reopened := false
	err := txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		reopened = false
		return pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM returns WHERE id=$1 FOR UPDATE`, att.returnID); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE refunds SET status='FAILED', provider_ref='', provider_status=$3, failure_reason=$4, settled_at=NULL, updated_at=now()
			  WHERE id=$1 AND attempt=$2 AND status='PENDING' AND settled_at IS NOT NULL`, att.refundID, att.attempt, code, truncateRunes(reason.Error(), 1000))
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			var status string
			if err := tx.QueryRow(ctx, `UPDATE payments SET refunded_amount = refunded_amount - $2, updated_at = now(),
			        status = (CASE WHEN refunded_amount - $2 > 0 THEN 'PARTIALLY_REFUNDED' ELSE 'PAID' END)::payment_status
			  WHERE id=$1 AND refunded_amount >= $2 RETURNING status::text`, att.paymentID, att.amount).Scan(&status); err != nil {
				return fmt.Errorf("update payment: %w", err)
			}
			// An order has one open return. When the customer has asked for another one since,
			// that one can get the amount.
			if _, err := tx.Exec(ctx, `UPDATE returns r SET updated_at=now(), status=CASE WHEN EXISTS (
			        SELECT 1 FROM returns o WHERE o.order_id=r.order_id AND o.id<>r.id AND o.status IN ('REQUESTED','APPROVED','RECEIVED')) THEN 'CANCELLED' ELSE 'APPROVED' END
			  WHERE r.id=$1 AND r.status='REFUNDED'`, att.returnID); err != nil {
				return fmt.Errorf("reopen return: %w", err)
			}
			data := map[string]any{"returnId": cart.UUIDString(att.returnID), "orderId": cart.UUIDString(att.orderID), "refundId": cart.UUIDString(att.refundID), "amount": att.amount, "code": code}
			payload, err := json.Marshal(data)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO payment_events(payment_id,status,payload) VALUES($1,$2::payment_status,$3::jsonb || '{"event":"refund.failed"}')`, att.paymentID, status, payload); err != nil {
				return fmt.Errorf("insert payment event: %w", err)
			}
			delete(data, "orderId")
			data[rbac.StaffOrderKey] = cart.UUIDString(att.orderID)
			if payload, err = json.Marshal(data); err != nil {
				return err
			}
			if _, err := dbgen.New(tx).NotifyStaff(ctx, dbgen.NotifyStaffParams{
				Type: RefundFailedType, Title: "Pengembalian dana gagal", Data: payload, TenantID: att.tenantID, Roles: rbac.RolesWith(rbac.PermRefundsWrite),
				Body: "Penyedia pembayaran membatalkan pengembalian dana. Pelanggan belum menerima uangnya: buka retur ini dan ulangi.",
			}); err != nil {
				return fmt.Errorf("notify staff: %w", err)
			}
			reopened = true
			return nil
		})
	})
	if err != nil {
		return err
	}
	if !reopened {
		return nil // somebody else changed it meanwhile
	}
	obs.IncPaymentRefundNeeded(att.provider, obs.RefundReasonRefundFailed)
	f.Logger.Error().Str("refund_id", cart.UUIDString(att.refundID)).Str("return_id", cart.UUIDString(att.returnID)).Str("tenant_id", cart.UUIDString(att.tenantID)).
		Str("provider", att.provider).Str("code", code).Int64("amount", att.amount).Msg("refund.failed: the gateway gave an accepted refund up; the return is open again")
	return nil
}
