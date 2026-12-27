// Package reservation releases what an order holds. ReleaseOrder gives back the
// stock, flash-sale quota and voucher use of an order that ends unpaid.
// ReleasePaidOrder returns the stock and quota of a paid order an admin cancels;
// its voucher was used and stays used.
//
// Lock order. Every transaction that touches settlement rows takes locks in
// this order, so none of them can deadlock with another:
//
//  0. carts row (of a merge both, in ascending id), then its cart_items
//  1. orders row (GetOrderByIDForUpdate / LockPendingOrderForExpiry)
//  2. payments rows of that order
//  3. inventory_reservations rows, ascending variant_id
//  4. product_variants rows, ascending variant_id
//  5. flash_sale_order_items, then flash_sale_items in ascending id
//  6. vouchers rows, ascending id, then their voucher_usages
//
// Checkout follows steps 4 to 6 for the order it creates (all variants first,
// then all flash-sale items, then the voucher). The orphan sweep (checkout-expiry Phase A) holds
// no order lock: it only touches reservations of orders that are already
// CANCELLED or EXPIRED and uses SKIP LOCKED, then steps 4 to 6.
package reservation

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Queries is the subset of generated queries the release needs. *dbgen.Queries
// (bound to a transaction) satisfies it.
type Queries interface {
	ListReservedInventoryByOrderForUpdate(ctx context.Context, orderID pgtype.UUID) ([]dbgen.InventoryReservation, error)
	TransitionInventoryReservation(ctx context.Context, arg dbgen.TransitionInventoryReservationParams) (dbgen.InventoryReservation, error)
	ReleaseVariantStock(ctx context.Context, arg dbgen.ReleaseVariantStockParams) error
	LockFlashSaleItemsForOrders(ctx context.Context, orderIDs []pgtype.UUID) ([]pgtype.UUID, error)
	ReleaseFlashSaleReservations(ctx context.Context, orderID pgtype.UUID) error
	LockVouchersReservedByOrders(ctx context.Context, orderIDs []pgtype.UUID) ([]pgtype.UUID, error)
	ReleaseVoucherReservations(ctx context.Context, orderIDs []pgtype.UUID) (int64, error)
}

// ReleaseOrder moves every RESERVED reservation of the order to `to`
// (RELEASED or EXPIRED), returns the stock to its variant, and releases the
// order's reserved flash-sale quota and voucher use. The caller must already hold the order's
// row lock inside the same transaction. It returns the number of reservations
// released.
func ReleaseOrder(ctx context.Context, q Queries, orderID pgtype.UUID, to dbgen.InventoryReservationStatus) (int, error) {
	rows, err := q.ListReservedInventoryByOrderForUpdate(ctx, orderID)
	if err != nil {
		return 0, fmt.Errorf("list reservations: %w", err)
	}
	released := 0
	for _, r := range rows {
		if _, err := q.TransitionInventoryReservation(ctx, dbgen.TransitionInventoryReservationParams{
			ID: r.ID, FromStatus: dbgen.InventoryReservationStatusRESERVED, ToStatus: to,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return released, fmt.Errorf("transition reservation: %w", err)
		}
		if err := q.ReleaseVariantStock(ctx, dbgen.ReleaseVariantStockParams{ID: r.VariantID, Qty: r.Qty}); err != nil {
			return released, fmt.Errorf("release variant stock: %w", err)
		}
		released++
	}
	orderIDs := []pgtype.UUID{orderID}
	if err := ReleaseFlashSale(ctx, q, orderIDs); err != nil {
		return released, err
	}
	if _, err := ReleaseVouchers(ctx, q, orderIDs); err != nil {
		return released, err
	}
	return released, nil
}

// ReleaseVouchers gives back the voucher uses the orders reserved and returns
// how many vouchers changed. Uses of paid orders are never touched. Call it
// last: vouchers end the lock order.
func ReleaseVouchers(ctx context.Context, q Queries, orderIDs []pgtype.UUID) (int64, error) {
	if len(orderIDs) == 0 {
		return 0, nil
	}
	locked, err := q.LockVouchersReservedByOrders(ctx, orderIDs)
	if err != nil {
		return 0, fmt.Errorf("lock vouchers: %w", err)
	}
	if len(locked) == 0 {
		return 0, nil
	}
	n, err := q.ReleaseVoucherReservations(ctx, orderIDs)
	if err != nil {
		return 0, fmt.Errorf("release voucher reservations: %w", err)
	}
	return n, nil
}

// ReleaseFlashSale locks the flash-sale items the orders hold quota on (in
// ascending id) and releases that quota. Call it after all variant rows.
func ReleaseFlashSale(ctx context.Context, q Queries, orderIDs []pgtype.UUID) error {
	if len(orderIDs) == 0 {
		return nil
	}
	if _, err := q.LockFlashSaleItemsForOrders(ctx, orderIDs); err != nil {
		return fmt.Errorf("lock flash-sale items: %w", err)
	}
	for _, id := range orderIDs {
		if err := q.ReleaseFlashSaleReservations(ctx, id); err != nil {
			return fmt.Errorf("release flash-sale quota: %w", err)
		}
	}
	return nil
}

// PaidQueries is the subset of generated queries ReleasePaidOrder needs.
type PaidQueries interface {
	ListHeldInventoryByOrderForUpdate(ctx context.Context, arg dbgen.ListHeldInventoryByOrderForUpdateParams) ([]dbgen.InventoryReservation, error)
	TransitionInventoryReservation(ctx context.Context, arg dbgen.TransitionInventoryReservationParams) (dbgen.InventoryReservation, error)
	ReleaseVariantStock(ctx context.Context, arg dbgen.ReleaseVariantStockParams) error
	LockHeldFlashSaleItemsForOrder(ctx context.Context, arg dbgen.LockHeldFlashSaleItemsForOrderParams) ([]pgtype.UUID, error)
	ReleaseHeldFlashSaleQuota(ctx context.Context, arg dbgen.ReleaseHeldFlashSaleQuotaParams) error
}

// ReleasePaidOrder returns the stock and flash-sale quota of a paid order that
// is being cancelled. Settlement moved its reservations from RESERVED to
// COMMITTED; any that stayed RESERVED hold stock too. Rows that already are
// RELEASED or EXPIRED gave their stock back and are left alone, so every unit
// is returned once however often this runs. Same contract as ReleaseOrder: the
// caller holds the order's row lock in the same transaction, and the number of
// reservations released is returned.
//
// It does not touch the voucher: the order was paid with it.
func ReleasePaidOrder(ctx context.Context, q PaidQueries, tenantID, orderID pgtype.UUID) (int, error) {
	rows, err := q.ListHeldInventoryByOrderForUpdate(ctx, dbgen.ListHeldInventoryByOrderForUpdateParams{OrderID: orderID, TenantID: tenantID})
	if err != nil {
		return 0, fmt.Errorf("list held reservations: %w", err)
	}
	released := 0
	for _, r := range rows {
		if _, err := q.TransitionInventoryReservation(ctx, dbgen.TransitionInventoryReservationParams{
			ID: r.ID, FromStatus: r.Status, ToStatus: dbgen.InventoryReservationStatusRELEASED,
		}); err != nil {
			return released, fmt.Errorf("transition reservation: %w", err)
		}
		if err := q.ReleaseVariantStock(ctx, dbgen.ReleaseVariantStockParams{ID: r.VariantID, Qty: r.Qty}); err != nil {
			return released, fmt.Errorf("release variant stock: %w", err)
		}
		released++
	}
	if _, err := q.LockHeldFlashSaleItemsForOrder(ctx, dbgen.LockHeldFlashSaleItemsForOrderParams{OrderID: orderID, TenantID: tenantID}); err != nil {
		return released, fmt.Errorf("lock flash-sale items: %w", err)
	}
	if err := q.ReleaseHeldFlashSaleQuota(ctx, dbgen.ReleaseHeldFlashSaleQuotaParams{OrderID: orderID, TenantID: tenantID}); err != nil {
		return released, fmt.Errorf("release flash-sale quota: %w", err)
	}
	return released, nil
}
