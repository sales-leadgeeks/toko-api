// Package newsletter keeps the addresses that receive the newsletter of a store.
package newsletter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	netmail "net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
)

// Status of a subscriber. Only StatusSubscribed receives the newsletter.
const (
	StatusPending      = "PENDING"
	StatusSubscribed   = "SUBSCRIBED"
	StatusUnsubscribed = "UNSUBSCRIBED"
)

// confirmTTL is how long a confirmation link works.
const confirmTTL = 7 * 24 * time.Hour

// welcomeVoucher is offered in the welcome mail of a store that has it.
const welcomeVoucher = "WELCOME50K"

// Subscriber is a row of the staff list.
type Subscriber struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenantId"`
	Email     string    `json:"email"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Store is what the service reads and writes. Satisfied by *dbgen.Queries.
type Store interface {
	SubscribeNewsletter(context.Context, dbgen.SubscribeNewsletterParams) (dbgen.SubscribeNewsletterRow, error)
	RequestNewsletterConfirmation(context.Context, dbgen.RequestNewsletterConfirmationParams) (dbgen.RequestNewsletterConfirmationRow, error)
	ConfirmNewsletter(context.Context, dbgen.ConfirmNewsletterParams) (dbgen.ConfirmNewsletterRow, error)
	IsNewsletterConfirmed(context.Context, dbgen.IsNewsletterConfirmedParams) (bool, error)
	UnsubscribeNewsletter(context.Context, dbgen.UnsubscribeNewsletterParams) error
	ListNewsletterSubscribers(context.Context, dbgen.ListNewsletterSubscribersParams) ([]dbgen.ListNewsletterSubscribersRow, error)
	CountNewsletterSubscribers(context.Context, pgtype.UUID) (int64, error)
	GetVoucherByTenant(context.Context, dbgen.GetVoucherByTenantParams) (dbgen.GetVoucherByTenantRow, error)
}

// Service subscribes, confirms and unsubscribes addresses.
type Service struct {
	Q    Store
	Mail *mail.Mailer
	// DoubleOptIn asks new subscribers to confirm their address
	// (NEWSLETTER_DOUBLE_OPT_IN). Confirming and unsubscribing work either way,
	// because their links are already in people's mail.
	DoubleOptIn bool
	// Key signs unsubscribe tokens, see UnsubscribeKey.
	Key []byte
	// APIBaseURL is where mail programs reach this API (API_PUBLIC_BASE_URL). When
	// it is empty, mail has no one-click unsubscribe, only the page.
	APIBaseURL string
}

func errToken() error {
	return common.NewAppError("TOKEN_INVALID", "the link is not valid or has expired", http.StatusBadRequest, nil)
}

// Subscribe adds an address and returns it in its normal form with its status. With
// DoubleOptIn the answer is the same for every address, known or not.
func (s *Service) Subscribe(ctx context.Context, tenantID pgtype.UUID, rawEmail string, locale *string) (email, status string, err error) {
	email, err = parseEmail(rawEmail)
	if err != nil {
		return "", "", err
	}
	var language pgtype.Text
	if locale != nil {
		if err := mail.CheckLocale(*locale); err != nil {
			return "", "", err
		}
		language = pgtype.Text{String: *locale, Valid: true}
	}
	if s.DoubleOptIn {
		return email, StatusPending, s.requestConfirmation(ctx, tenantID, email, language)
	}
	row, err := s.Q.SubscribeNewsletter(ctx, dbgen.SubscribeNewsletterParams{TenantID: tenantID, Email: email, Locale: language})
	if err != nil {
		return "", "", fmt.Errorf("subscribe newsletter: %w", err)
	}
	s.sendWelcome(ctx, tenantID, row.ID, email, row.Locale)
	return email, row.Status, nil
}

// requestConfirmation mails a new link, or tells a subscriber that there is
// nothing to do.
func (s *Service) requestConfirmation(ctx context.Context, tenantID pgtype.UUID, email string, locale pgtype.Text) error {
	token, hash, err := newConfirmToken()
	if err != nil {
		return fmt.Errorf("newsletter token: %w", err)
	}
	row, err := s.Q.RequestNewsletterConfirmation(ctx, dbgen.RequestNewsletterConfirmationParams{
		TenantID: tenantID, Email: email, Locale: locale, TokenHash: hash, ExpiresAt: timestamp(time.Now().Add(confirmTTL)),
	})
	if err != nil {
		return fmt.Errorf("request newsletter confirmation: %w", err)
	}
	if row.Status == StatusSubscribed {
		s.send(ctx, tenantID, row.ID, email, row.Locale, mail.NewsletterDuplicate, mail.Data{})
		return nil
	}
	s.send(ctx, tenantID, row.ID, email, row.Locale, mail.NewsletterConfirm, mail.Data{
		Link: s.Mail.TokenLink("/newsletter/confirm", token), ValidFor: confirmTTL,
	})
	return nil
}

// Confirm uses a confirmation token. Pressing the button again answers the same
// for as long as the link is valid and the address is still subscribed. After an
// unsubscribe the link is worthless, so it cannot bring the address back.
func (s *Service) Confirm(ctx context.Context, tenantID pgtype.UUID, token string) error {
	now, hash := timestamp(time.Now()), common.Sha256Hex(strings.TrimSpace(token))
	row, err := s.Q.ConfirmNewsletter(ctx, dbgen.ConfirmNewsletterParams{Now: now, TenantID: tenantID, TokenHash: hash})
	if err == nil {
		s.sendWelcome(ctx, tenantID, row.ID, row.Email, row.Locale)
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("confirm newsletter: %w", err)
	}
	confirmed, err := s.Q.IsNewsletterConfirmed(ctx, dbgen.IsNewsletterConfirmedParams{TenantID: tenantID, TokenHash: hash, Now: now})
	if err != nil {
		return fmt.Errorf("check newsletter confirmation: %w", err)
	}
	if !confirmed {
		return errToken()
	}
	return nil
}

// Unsubscribe ends the subscription a token names. It succeeds again and again,
// and also when the address is not stored any more.
func (s *Service) Unsubscribe(ctx context.Context, token string) error {
	tenantID, subscriberID, ok := s.readUnsubscribeToken(strings.TrimSpace(token))
	if !ok {
		return errToken()
	}
	if err := s.Q.UnsubscribeNewsletter(ctx, dbgen.UnsubscribeNewsletterParams{TenantID: tenantID, ID: subscriberID}); err != nil {
		return fmt.Errorf("unsubscribe newsletter: %w", err)
	}
	return nil
}

// List returns the addresses of a store, newest first, and how many of all are
// subscribed.
func (s *Service) List(ctx context.Context, tenantID pgtype.UUID, limit, offset int32) ([]Subscriber, int64, error) {
	rows, err := s.Q.ListNewsletterSubscribers(ctx, dbgen.ListNewsletterSubscribersParams{TenantID: tenantID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, fmt.Errorf("list subscribers: %w", err)
	}
	total, err := s.Q.CountNewsletterSubscribers(ctx, tenantID)
	if err != nil {
		return nil, 0, fmt.Errorf("count subscribers: %w", err)
	}
	items := make([]Subscriber, 0, len(rows))
	for _, r := range rows {
		items = append(items, Subscriber{
			ID:        uuid.UUID(r.ID.Bytes).String(),
			TenantID:  uuid.UUID(r.TenantID.Bytes).String(),
			Email:     r.Email,
			Status:    r.Status,
			CreatedAt: r.CreatedAt.Time,
			UpdatedAt: r.UpdatedAt.Time,
		})
	}
	return items, total, nil
}

func (s *Service) sendWelcome(ctx context.Context, tenantID, id pgtype.UUID, email, locale string) {
	data := mail.Data{Link: s.Mail.Page("/products")}
	voucher, err := s.Q.GetVoucherByTenant(ctx, dbgen.GetVoucherByTenantParams{TenantID: tenantID, Code: welcomeVoucher})
	switch {
	case err == nil && voucher.Kind == dbgen.DiscountKindFixedAmount:
		data.Voucher = &mail.Voucher{Code: voucher.Code, Amount: voucher.Value}
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		zerolog.Ctx(ctx).Warn().Err(err).Msg("newsletter: welcome voucher not loaded")
	}
	s.send(ctx, tenantID, id, email, locale, mail.NewsletterWelcome, data)
}

// send adds what every newsletter mail has: the way out. The storefront's page is
// linked once DoubleOptIn is on, since the page has to be live for that
// (docs/OPERATOR_TODO.md OP-21). Before, only mail programs offer the way out.
func (s *Service) send(ctx context.Context, tenantID, id pgtype.UUID, email, locale, name string, data mail.Data) {
	token := s.unsubscribeToken(tenantID, id)
	if s.DoubleOptIn {
		data.Unsubscribe = s.Mail.TokenLink("/newsletter/unsubscribe", token)
	}
	if s.APIBaseURL != "" {
		data.UnsubscribeOneClick = strings.TrimRight(s.APIBaseURL, "/") + "/api/v1/newsletter/unsubscribe?token=" + url.QueryEscape(token)
	}
	s.Mail.SendForStore(ctx, tenantID, email, locale, name, data)
}

// parseEmail returns the address of what was typed, without a display name.
func parseEmail(raw string) (string, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return "", common.ErrValidation("email", "email is required")
	}
	parsed, err := netmail.ParseAddress(raw)
	if err != nil || len(parsed.Address) > 254 {
		return "", common.ErrValidation("email", "invalid email address")
	}
	return parsed.Address, nil
}

func timestamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
