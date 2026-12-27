package mail

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// StoreQuery finds what a mail says about the store. Satisfied by *dbgen.Queries.
type StoreQuery interface {
	GetStoreForMail(ctx context.Context, tenantID pgtype.UUID) (dbgen.GetStoreForMailRow, error)
}

// defaultStore signs a mail whose store cannot be looked up.
const defaultStore = "Toko"

// sendTimeout bounds the lookup before a mail is sent. The sender has a timeout of
// its own.
const sendTimeout = 10 * time.Second

// Mailer sends the mail that a request causes itself: account and newsletter
// mail. The mail of domain events goes through the queue (internal/notify).
type Mailer struct {
	Sender common.EmailSender
	// Stores is optional; without it every mail is signed with a general name.
	Stores StoreQuery
	// BaseURL is the storefront (PUBLIC_BASE_URL).
	BaseURL string
	// Background runs the sending. The time an answer takes must not tell whether
	// an address is known, so requests do not wait for it. Nil runs it inline.
	Background func(func())
}

// Send renders the mail name for the store of the request and sends it in the
// background. A failure is logged and not returned: the caller could only tell
// the client that the address exists.
func (m *Mailer) Send(ctx context.Context, to, locale, name string, d Data) {
	if m == nil || m.Sender == nil {
		return
	}
	work := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
		defer cancel()
		logger := zerolog.Ctx(ctx).With().Str("mail", name).Logger()
		store := m.store(ctx)
		d.Store, d.Contact = store.Name, store.Contact
		msg, err := Render(name, locale, d)
		if err == nil {
			msg.To = to
			err = common.SendEmail(m.Sender, msg)
		}
		if err != nil {
			logger.Error().Err(err).Msg("email not sent")
		}
	}
	if m.Background == nil {
		work()
		return
	}
	m.Background(work)
}

func (m *Mailer) store(ctx context.Context) dbgen.GetStoreForMailRow {
	raw, _ := tenant.FromContext(ctx)
	if id, ok := common.ParseUUID(raw); ok && m.Stores != nil {
		store, err := m.Stores.GetStoreForMail(ctx, id)
		if err == nil {
			return store
		}
		zerolog.Ctx(ctx).Warn().Err(err).Msg("mail: store not found")
	}
	return dbgen.GetStoreForMailRow{Name: defaultStore}
}

// Page is the address of a storefront page, or empty without a base URL.
func (m *Mailer) Page(path string) string {
	if m == nil {
		return ""
	}
	return Page(m.BaseURL, path)
}

// TokenLink is the address of a storefront page that takes a token.
func (m *Mailer) TokenLink(path, token string) string {
	if m == nil {
		return ""
	}
	return Link(m.BaseURL, path, token)
}
