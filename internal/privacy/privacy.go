// Package privacy holds what customers decide about their data: their
// preferences, the export of everything stored about them, and the deletion of
// their account. docs/ops/DATA_PROTECTION.md lists the data and how long it stays.
package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/mail"
)

// Preferences are the choices of one customer. The JSON is also what is kept as
// evidence of each choice.
type Preferences struct {
	MarketingEmails   bool   `json:"marketingEmails"`
	OrderUpdates      bool   `json:"orderUpdates"`
	SecurityAlerts    bool   `json:"securityAlerts"`
	ProfileVisibility string `json:"profileVisibility"`
	DataProcessing    bool   `json:"dataProcessing"`
	AnalyticsTracking bool   `json:"analyticsTracking"`
	CartReminders     bool   `json:"cartReminders"`
}

// Defaults apply until a customer saves a choice. Marketing, tracking and reminders
// need consent, so they are off.
func Defaults() Preferences {
	return Preferences{OrderUpdates: true, SecurityAlerts: true, ProfileVisibility: "private", DataProcessing: true}
}

// Service reads and writes the data.
type Service struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
	// Mail, when set, confirms the deletion of an account.
	Mail *mail.Mailer
}

// Get returns the preferences of a customer.
func (s *Service) Get(ctx context.Context, user pgtype.UUID) (Preferences, error) {
	row, err := s.Q.GetPrivacyPreferences(ctx, user)
	if errors.Is(err, pgx.ErrNoRows) {
		return Defaults(), nil
	}
	return Preferences{
		MarketingEmails: row.MarketingEmails, OrderUpdates: row.OrderUpdates, SecurityAlerts: row.SecurityAlerts,
		ProfileVisibility: row.ProfileVisibility, DataProcessing: row.DataProcessing, AnalyticsTracking: row.AnalyticsTracking,
		CartReminders: row.CartReminders,
	}, err
}

// AllowsAnalytics tells whether a customer agreed to be counted in statistics and
// to recommendations made from what they look at.
func (s *Service) AllowsAnalytics(ctx context.Context, user pgtype.UUID) (bool, error) {
	p, err := s.Get(ctx, user)
	return p.AnalyticsTracking && p.DataProcessing, err
}

// Save stores the preferences and keeps a record of the choice. Switching analytics
// off also deletes which products the customer looked at.
func (s *Service) Save(ctx context.Context, user pgtype.UUID, p Preferences) error {
	switch p.ProfileVisibility {
	case "public", "friends", "private":
	default:
		return common.NewAppError("BAD_REQUEST", "invalid profile visibility", http.StatusBadRequest, nil)
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := s.Q.WithTx(tx)
		err := q.SavePrivacyPreferences(ctx, dbgen.SavePrivacyPreferencesParams{
			UserID: user, MarketingEmails: p.MarketingEmails, OrderUpdates: p.OrderUpdates, SecurityAlerts: p.SecurityAlerts,
			ProfileVisibility: p.ProfileVisibility, DataProcessing: p.DataProcessing, AnalyticsTracking: p.AnalyticsTracking,
			CartReminders: p.CartReminders,
		})
		if err != nil || (p.AnalyticsTracking && p.DataProcessing) {
			return err
		}
		// After the preferences, which wait for a view that is being stored.
		return q.DeleteUserProductViews(ctx, user)
	})
}

// Delete removes an account and what is known about the person. Orders, payments,
// returns and refunds stay for the books, without the person. It refuses while an
// order or a return still needs the customer's details, or while a store would lose
// its last owner.
func (s *Service) Delete(ctx context.Context, user pgtype.UUID) error {
	var account dbgen.LockUserForDeletionRow
	// Two people who reviewed the same products can meet in their ratings.
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		var err error
		account, err = q.LockUserForDeletion(ctx, user)
		if errors.Is(err, pgx.ErrNoRows) {
			return common.ErrUnauthorized()
		}
		if err != nil {
			return err
		}
		if err := q.LockStaffOfOwnedStores(ctx, user); err != nil {
			return err
		}
		blockers, err := q.CountDeletionBlockers(ctx, user)
		if err != nil {
			return err
		}
		if blockers.Stores > 0 {
			return common.NewAppError("LAST_OWNER", "a store must keep at least one active owner", http.StatusConflict, nil)
		}
		if blockers.Orders > 0 || blockers.Returns > 0 {
			return &common.AppError{
				HTTPStatus: http.StatusConflict, Code: "ACCOUNT_HAS_OPEN_ORDERS",
				Message: "the account can be deleted once its orders and returns are finished",
				Details: map[string]any{"orders": blockers.Orders, "returns": blockers.Returns},
			}
		}
		// In this order: events and payments are found through the orders of the user.
		for _, step := range []func() error{
			func() error { return q.ForgetUserInEvents(ctx, user) },
			func() error { return q.ForgetUserInPayments(ctx, user) },
			func() error { return q.ForgetUserInOrders(ctx, user) },
			func() error { return q.ForgetUserInReturns(ctx, user) },
			func() error { return q.ForgetUserInPaymentProofs(ctx, user) },
			func() error { return q.ForgetUserInVoucherUsages(ctx, user) },
			func() error { return q.ForgetAuthorOfSupportMessages(ctx, user) },
			func() error { return q.ForgetAuthorOfAnswers(ctx, user) },
			func() error { return q.DeleteUserCarts(ctx, user) },
			func() error { return q.DeleteUserRecommendations(ctx, user) },
			func() error {
				if !account.EmailVerifiedAt.Valid {
					return nil // the address may be somebody else's
				}
				return q.DeleteNewsletterSubscriptions(ctx, account.Email)
			},
			func() error { return q.DeleteUser(ctx, user) },
			// Last: the preferences, deleted with the user, wait for a view that is being stored.
			func() error { return q.DeleteUserProductViews(ctx, user) },
		} {
			if err := step(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Sent directly: an event would keep the address of a deleted account.
	if account.EmailVerifiedAt.Valid { // another person may own an address that was never confirmed
		s.Mail.Send(ctx, account.Email, account.Locale, mail.AccountDeleted, mail.Data{Name: account.Name, At: time.Now()})
	}
	return nil
}

// The most rows and bytes of one section, and the most bytes of all of them. Nobody comes
// near them by shopping.
const (
	maxExportRows  = 20_000
	maxExportSize  = 5_000_000
	maxExportTotal = 20_000_000
)

// exporting allows one export at a time: each holds a database connection, and all of its
// data in memory.
var exporting = make(chan struct{}, 1)

// Export returns everything stored about a customer. incomplete names the sections that were
// cut because they are very long.
func (s *Service) Export(ctx context.Context, user pgtype.UUID) (map[string]any, error) {
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case exporting <- struct{}{}:
		defer func() { <-exporting }()
	case <-wait.Done():
		return nil, common.NewAppError("UNAVAILABLE", "other exports are still running, please try again later", http.StatusServiceUnavailable, nil)
	}
	data := map[string]any{"exportedAt": time.Now().UTC()}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TimeZone = 'UTC'`); err != nil {
			return err
		}
		cut, size := []string{}, 0
		for _, section := range exportSections {
			// The parts stay as Postgres writes them, so that they are in memory once.
			value, full := json.RawMessage("null"), true
			var err error
			if section.single {
				err = tx.QueryRow(ctx, `SELECT to_jsonb(x) FROM (`+section.sql+`) x`, user).Scan(&value)
			} else {
				err = tx.QueryRow(ctx, `WITH r AS (SELECT row_number() OVER () AS n, to_jsonb(x) AS j FROM (`+section.sql+`) x LIMIT $2 + 1),
					sized AS (SELECT n, j, sum(octet_length(j::text)) OVER (ORDER BY n) AS size FROM r)
					SELECT COALESCE(jsonb_agg(j ORDER BY n) FILTER (WHERE n <= $2 AND size <= $3), '[]'), COALESCE(bool_and(n <= $2 AND size <= $3), true) FROM sized`,
					user, maxExportRows, max(min(maxExportSize, maxExportTotal-size), 0)).Scan(&value, &full)
			}
			if errors.Is(err, pgx.ErrNoRows) {
				err = nil // a single section without a row is null
			}
			if err != nil {
				return errors.Join(errors.New("export "+section.key), err)
			}
			if section.cut != "" && full {
				if err := tx.QueryRow(ctx, `SELECT NOT (`+section.cut+`)`, user).Scan(&full); err != nil {
					return errors.Join(errors.New("export "+section.key), err)
				}
			}
			data[section.key] = value
			size += len(value)
			if !full {
				cut = append(cut, section.key)
			}
		}
		data["incomplete"] = cut
		return nil
	})
	if profile, _ := data["profile"].(json.RawMessage); err == nil && string(profile) == "null" {
		return nil, common.ErrNotFound("user not found")
	}
	return data, err
}

// inTx runs f in one transaction, and again after a deadlock.
func (s *Service) inTx(ctx context.Context, f func(*dbgen.Queries) error) error {
	return txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return f(s.Q.WithTx(tx)) })
	})
}
