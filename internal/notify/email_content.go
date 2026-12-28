package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/reservation"
)

// ContentStore is what EmailContent reads. Satisfied by *dbgen.Queries.
type ContentStore interface {
	GetStoreForMail(ctx context.Context, tenantID pgtype.UUID) (dbgen.GetStoreForMailRow, error)
	GetOrderForMail(ctx context.Context, arg dbgen.GetOrderForMailParams) (dbgen.GetOrderForMailRow, error)
	ListInvoiceItems(ctx context.Context, arg dbgen.ListInvoiceItemsParams) ([]dbgen.ListInvoiceItemsRow, error)
	GetShipmentForMail(ctx context.Context, arg dbgen.GetShipmentForMailParams) (dbgen.GetShipmentForMailRow, error)
	GetReturnForMail(ctx context.Context, arg dbgen.GetReturnForMailParams) (dbgen.GetReturnForMailRow, error)
	GetMailRecipient(ctx context.Context, id pgtype.UUID) (dbgen.GetMailRecipientRow, error)
	GetCartForReminder(ctx context.Context, arg dbgen.GetCartForReminderParams) ([]dbgen.GetCartForReminderRow, error)
	reservation.PaymentQueries
	reservation.MoneyQueries
}

// Content is what a mail shows and its language.
type Content struct {
	Locale string
	Data   mail.Data
}

// EmailContent loads what the mail of an event shows. Everything is read when the
// mail is sent, and only from the store the event belongs to.
type EmailContent struct {
	Q ContentStore
	// BaseURL is the storefront the buttons lead to (PUBLIC_BASE_URL).
	BaseURL string
	// Home is the operator's own store. Texts of the others are shown without links.
	Home pgtype.UUID
}

func (c EmailContent) title(tenantID pgtype.UUID, title string) string {
	if tenantID == c.Home {
		return oneLine(title)
	}
	return mail.WithoutLinks(title)
}

// emailPayload are the fields of event payloads that mail uses besides the
// recipient.
type emailPayload struct {
	TenantID      string `json:"tenantId"`
	UserID        string `json:"userId"`
	ReturnID      string `json:"returnId"`
	ProductTitle  string `json:"productTitle"`
	ProductSlug   string `json:"productSlug"`
	Price         int64  `json:"price"`
	PreviousPrice int64  `json:"previousPrice"`
}

// Load implements ContentLoader. ok is false when the order or the account is
// gone, and when the customer switched off order updates and the mail is one.
func (c EmailContent) Load(ctx context.Context, event dbgen.DomainEvent) (Content, bool, error) {
	var payload emailPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return Content{}, false, nil
	}
	tenantID := event.TenantID
	if !tenantID.Valid {
		tenantID, _ = common.ParseUUID(payload.TenantID)
	}
	store, err := c.Q.GetStoreForMail(ctx, tenantID)
	if err != nil {
		return Content{}, false, ignoreMissing("store", err)
	}
	store = mail.Shown(store, tenantID == c.Home)
	content := Content{Data: mail.Data{Store: store.Name, Contact: store.Contact, At: event.OccurredAt.Time}}

	load := c.loadOrder
	switch event.Topic {
	case events.TopicAlertBackInStock, events.TopicAlertPriceDrop:
		load = c.loadAlert
	case events.TopicCartReminder:
		load = c.loadCart
	}
	ok, err := load(ctx, tenantID, event, payload, &content)
	return content, ok, err
}

func (c EmailContent) loadAlert(ctx context.Context, tenantID pgtype.UUID, _ dbgen.DomainEvent, payload emailPayload, content *Content) (bool, error) {
	userID, _ := common.ParseUUID(payload.UserID)
	user, err := c.Q.GetMailRecipient(ctx, userID)
	if err != nil {
		return false, ignoreMissing("recipient", err)
	}
	content.Locale, content.Data.Name = user.Locale, user.Name
	content.Data.Product = &mail.Product{Title: c.title(tenantID, payload.ProductTitle), Price: payload.Price, PreviousPrice: payload.PreviousPrice}
	content.Data.Link = mail.Page(c.BaseURL, "/products/"+url.PathEscape(payload.ProductSlug))
	return true, nil
}

// maxCartLines is how many lines of a cart a reminder shows.
const maxCartLines = 5

func (c EmailContent) loadCart(ctx context.Context, tenantID pgtype.UUID, event dbgen.DomainEvent, payload emailPayload, content *Content) (bool, error) {
	userID, _ := common.ParseUUID(payload.UserID)
	rows, err := c.Q.GetCartForReminder(ctx, dbgen.GetCartForReminderParams{ID: event.AggregateID, TenantID: tenantID, UserID: userID})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	content.Locale, content.Data.Name = rows[0].CustomerLocale, rows[0].CustomerName
	for _, row := range rows[:min(len(rows), maxCartLines)] {
		content.Data.Cart = append(content.Data.Cart, mail.Item{Title: c.title(tenantID, row.Title), Qty: row.Qty, Subtotal: row.Subtotal})
	}
	content.Data.Link = mail.Page(c.BaseURL, "/cart")
	content.Data.Unsubscribe = mail.Page(c.BaseURL, "/account/privacy")
	return true, nil
}

func (c EmailContent) loadOrder(ctx context.Context, tenantID pgtype.UUID, event dbgen.DomainEvent, payload emailPayload, content *Content) (bool, error) {
	orderID, _ := events.OrderIDFor(event)
	row, err := c.Q.GetOrderForMail(ctx, dbgen.GetOrderForMailParams{ID: orderID, TenantID: tenantID})
	if err != nil {
		return false, ignoreMissing("order", err)
	}
	if isShipmentProgress(event.Topic) && !row.OrderUpdates {
		return false, nil
	}

	order := &mail.Order{
		Number: row.OrderNumber.String, PlacedAt: row.CreatedAt.Time, PayBefore: row.PayBefore.Time,
		Subtotal: row.PricingSubtotal, Discount: row.PricingDiscount, Shipping: row.PricingShipping,
		Tax: row.PricingTax, Total: row.PricingTotal,
	}
	if order.Number == "" {
		// Orders from before order numbers. Invoices name them the same way.
		order.Number = fmt.Sprintf("%x", row.ID.Bytes[:4])
	}
	content.Locale, content.Data.Name, content.Data.Order = row.CustomerLocale, row.CustomerName, order

	page := "/account/orders/" + uuidFrom(row.ID)
	switch event.Topic {
	case events.TopicOrderCreated, events.TopicOrderPaid, events.TopicOrderCanceled:
		items, err := c.Q.ListInvoiceItems(ctx, dbgen.ListInvoiceItemsParams{OrderID: orderID, TenantID: tenantID})
		if err != nil {
			return false, fmt.Errorf("order items: %w", err)
		}
		for _, item := range items {
			order.Items = append(order.Items, mail.Item{Title: c.title(tenantID, item.Title), Qty: item.Qty, Subtotal: item.Subtotal})
		}
		if event.Topic != events.TopicOrderCanceled {
			order.Address = addressLines(row.ShippingAddress)
		} else if err := reservation.Paid(ctx, c.Q, orderID); err != nil {
			if !reservation.MoneyIsGone(err) {
				return false, err
			}
			left, err := reservation.MoneyLeft(ctx, c.Q, orderID)
			if err != nil {
				return false, err
			}
			order.Settled = !left
		}
	case events.TopicShipmentShipped, events.TopicShipmentOutForDelivery, events.TopicShipmentDelivered:
		shipment, err := c.Q.GetShipmentForMail(ctx, dbgen.GetShipmentForMailParams{ID: event.AggregateID, TenantID: tenantID})
		if err := ignoreMissing("shipment", err); err != nil {
			return false, err
		}
		content.Data.Shipment = &mail.Shipment{Courier: shorten(c.title(tenantID, shipment.Courier), 50), TrackingNumber: shorten(c.title(tenantID, shipment.TrackingNumber), 100)}
		order.Address = addressLines(row.ShippingAddress)
		if event.Topic != events.TopicShipmentDelivered {
			page = "/order/tracking/" + uuidFrom(row.ID)
		}
	case events.TopicReturnRequested, events.TopicReturnApproved, events.TopicReturnRejected,
		events.TopicReturnReceived, events.TopicReturnCanceled, events.TopicReturnRefunded:
		returnID, _ := common.ParseUUID(payload.ReturnID)
		ret, err := c.Q.GetReturnForMail(ctx, dbgen.GetReturnForMailParams{ID: returnID, TenantID: tenantID})
		if err := ignoreMissing("return", err); err != nil {
			return false, err
		}
		content.Data.Return = &mail.Return{Reason: shorten(mail.WithoutLinks(ret.Reason), 300), RefundAmount: ret.RefundAmount}
		page = "/returns"
	}
	content.Data.Link = mail.Page(c.BaseURL, page)
	return true, nil
}

// isShipmentProgress tells which mail the order updates choice of a customer
// (GET /users/me/privacy) covers. Mail about the order itself, its payment, its
// return and the refund is part of the sale and is always sent.
func isShipmentProgress(topic string) bool {
	switch topic {
	case events.TopicShipmentShipped, events.TopicShipmentOutForDelivery, events.TopicShipmentDelivered:
		return true
	}
	return false
}

// ignoreMissing passes on failures of the database, which the queue retries, but
// not a missing row.
func ignoreMissing(what string, err error) error {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

// addressLines renders the address stored with an order.
func addressLines(raw []byte) []string {
	var a struct {
		ReceiverName string `json:"receiverName"`
		Phone        string `json:"phone"`
		Line1        string `json:"addressLine1"`
		Line2        string `json:"addressLine2"`
		City         string `json:"city"`
		Province     string `json:"province"`
		PostalCode   string `json:"postalCode"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &a) != nil {
		return nil
	}
	var lines []string
	for _, line := range []string{a.ReceiverName, a.Phone, a.Line1, a.Line2, a.City + " " + a.PostalCode, a.Province} {
		if line = mail.WithoutLinks(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func shorten(s string, limit int) string {
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
