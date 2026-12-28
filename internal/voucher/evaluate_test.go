package voucher

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

type evalStub struct {
	stubQueries
	scopes []dbgen.ListProductScopesRow
	locked bool
}

func (s *evalStub) GetVoucherByCodeForUpdate(ctx context.Context, arg dbgen.GetVoucherByCodeForUpdateParams) (dbgen.Voucher, error) {
	s.locked = true
	return s.stubQueries.GetVoucherByCodeForUpdate(ctx, arg)
}

func (s *evalStub) GetVoucherByCode(ctx context.Context, arg dbgen.GetVoucherByCodeParams) (dbgen.Voucher, error) {
	return s.stubQueries.GetVoucherByCodeForUpdate(ctx, dbgen.GetVoucherByCodeForUpdateParams(arg))
}

func (s *evalStub) ListProductScopes(context.Context, dbgen.ListProductScopesParams) ([]dbgen.ListProductScopesRow, error) {
	return s.scopes, nil
}

func int4(v int32) pgtype.Int4 { return pgtype.Int4{Int32: v, Valid: true} }

func TestEvaluate(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) pgtype.Timestamptz { return pgtype.Timestamptz{Time: now.Add(d), Valid: true} }
	product, category, brand := uuidToPg(uuid.New()), uuidToPg(uuid.New()), uuidToPg(uuid.New())
	other := uuidToPg(uuid.New())
	scopes := []dbgen.ListProductScopesRow{{ID: product, CategoryID: category, BrandID: brand}, {ID: other}}
	lines := []Line{{ProductID: product, Subtotal: 6000}, {ProductID: other, Subtotal: 4000}}

	tests := []struct {
		name     string
		change   func(*dbgen.Voucher)
		used     int64
		guest    bool
		fallback int
		want     int64
		reason   Reason
		code     string
		status   int
	}{
		{name: "fixed amount", want: 1000},
		{name: "fixed amount never exceeds the lines", change: func(v *dbgen.Voucher) { v.Value = 99_999 }, want: 10_000},
		{name: "percent rounds down", change: func(v *dbgen.Voucher) {
			v.Kind, v.PercentBps, v.MinSpend = dbgen.DiscountKindPercent, int4(1), 0
		}, want: 1},
		{name: "product scope", change: func(v *dbgen.Voucher) {
			v.Kind, v.PercentBps, v.ProductIds = dbgen.DiscountKindPercent, int4(5000), []pgtype.UUID{product}
		}, want: 3000},
		{name: "category scope", change: func(v *dbgen.Voucher) {
			v.Kind, v.PercentBps, v.CategoryIds = dbgen.DiscountKindPercent, int4(5000), []pgtype.UUID{category}
		}, want: 3000},
		{name: "any scope matches", change: func(v *dbgen.Voucher) {
			v.Kind, v.PercentBps = dbgen.DiscountKindPercent, int4(5000)
			v.ProductIds, v.BrandIds = []pgtype.UUID{uuidToPg(uuid.New())}, []pgtype.UUID{brand}
		}, want: 3000},
		{name: "no eligible product", change: func(v *dbgen.Voucher) { v.ProductIds = []pgtype.UUID{uuidToPg(uuid.New())} },
			reason: ReasonNoEligibleItems, code: CodeNotApplicable, status: http.StatusConflict},
		{name: "not started", change: func(v *dbgen.Voucher) { v.ValidFrom = at(time.Hour) }, reason: ReasonNotStarted, code: CodeNotApplicable, status: http.StatusConflict},
		{name: "expired", change: func(v *dbgen.Voucher) { v.ValidTo = at(-time.Hour) }, reason: ReasonExpired, code: CodeNotApplicable, status: http.StatusConflict},
		{name: "minimum spend", change: func(v *dbgen.Voucher) { v.MinSpend = 10_001 }, reason: ReasonMinSpend, code: CodeNotApplicable, status: http.StatusConflict},
		{name: "minimum spend met exactly", change: func(v *dbgen.Voucher) { v.MinSpend = 10_000 }, want: 1000},
		{name: "usage limit", change: func(v *dbgen.Voucher) { v.UsageLimit, v.UsedCount = int4(3), 3 }, reason: ReasonUsageLimit, code: CodeUsageExceeded, status: http.StatusConflict},
		{name: "per-user NULL uses the default", used: 2, fallback: 2, reason: ReasonPerUserLimit, code: CodeUsageExceeded, status: http.StatusConflict},
		{name: "per-user NULL with an unlimited default", used: 9, fallback: 0, want: 1000},
		{name: "per-user 0 is unlimited", change: func(v *dbgen.Voucher) { v.PerUserLimit = int4(0) }, used: 9, fallback: 1, want: 1000},
		{name: "per-user value beats the default", change: func(v *dbgen.Voucher) { v.PerUserLimit = int4(3) }, used: 2, fallback: 1, want: 1000},
		{name: "a guest has no per-user count", used: 9, fallback: 1, guest: true, want: 1000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := newVoucher(1000, 0, 0)
			if tc.change != nil {
				tc.change(&v)
			}
			user := uuidToPg(uuid.New())
			if tc.guest {
				user = pgtype.UUID{}
			}
			q := &evalStub{stubQueries: stubQueries{voucher: v, usageCount: tc.used}, scopes: scopes}
			ev, err := Evaluate(context.Background(), q, now, tc.fallback, EvaluateInput{TenantID: v.TenantID, Code: " PROMO ", UserID: user, Lines: lines})
			if tc.reason == "" {
				if err != nil || ev.Discount != tc.want {
					t.Fatalf("discount = %d, err = %v; want %d", ev.Discount, err, tc.want)
				}
				return
			}
			var rejection *Rejection
			if !errors.As(err, &rejection) {
				t.Fatalf("err = %v, want a rejection", err)
			}
			app := rejection.AppError()
			if rejection.Reason != tc.reason || app.Code != tc.code || app.HTTPStatus != tc.status {
				t.Fatalf("got %s %s %d, want %s %s %d", rejection.Reason, app.Code, app.HTTPStatus, tc.reason, tc.code, tc.status)
			}
			details := app.Details.(map[string]any)
			if details["reason"] != string(tc.reason) || details["voucherCode"] != "PROMO" {
				t.Fatalf("details = %v", details)
			}
			if _, has := details["minSpend"]; has != (tc.reason == ReasonMinSpend) {
				t.Fatalf("minSpend presence in %v", details)
			}
		})
	}
}

func TestEvaluateUnknownCode(t *testing.T) {
	v := newVoucher(1000, 0, 0)
	for name, in := range map[string]EvaluateInput{
		"unknown code":   {TenantID: v.TenantID, Code: "NOPE"},
		"empty code":     {TenantID: v.TenantID, Code: "  "},
		"another tenant": {TenantID: uuidToPg(uuid.New()), Code: "PROMO"},
		"no tenant":      {Code: "PROMO"},
	} {
		in.Lines = []Line{{Subtotal: 10_000}}
		_, err := Evaluate(context.Background(), &evalStub{stubQueries: stubQueries{voucher: v}}, time.Now(), 1, in)
		var rejection *Rejection
		if !errors.As(err, &rejection) || rejection.Code() != CodeInvalid || rejection.AppError().HTTPStatus != http.StatusBadRequest {
			t.Fatalf("%s: err = %v, want 400 %s", name, err, CodeInvalid)
		}
	}
}

func TestEvaluateFailureIsNotARejection(t *testing.T) {
	v := newVoucher(1000, 0, 0)
	q := &evalStub{stubQueries: stubQueries{voucher: v, usageErr: errors.New("connection lost")}}
	_, err := Evaluate(context.Background(), q, time.Now(), 1, EvaluateInput{TenantID: v.TenantID, Code: "PROMO", UserID: uuidToPg(uuid.New()), Lines: []Line{{Subtotal: 10_000}}})
	var rejection *Rejection
	if err == nil || errors.As(err, &rejection) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
}

func TestEvaluateLocksOnRequest(t *testing.T) {
	v := newVoucher(1000, 0, 0)
	for _, lock := range []bool{false, true} {
		q := &evalStub{stubQueries: stubQueries{voucher: v}}
		if _, err := Evaluate(context.Background(), q, time.Now(), 0, EvaluateInput{TenantID: v.TenantID, Code: "PROMO", Lines: []Line{{Subtotal: 10_000}}, Lock: lock}); err != nil {
			t.Fatal(err)
		}
		if q.locked != lock {
			t.Fatalf("locked = %v, want %v", q.locked, lock)
		}
	}
}
