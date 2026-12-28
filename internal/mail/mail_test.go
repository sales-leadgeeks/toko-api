package mail

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
)

// Run `go test ./internal/mail -update` after a change of the wording or a layout,
// and review the difference in testdata.
var update = flag.Bool("update", false, "rewrite the golden files")

const shop = "https://shop.example"

// sent is in the evening of 31 December in UTC and in the new year in Jakarta.
var sent = time.Date(2026, 12, 31, 20, 4, 0, 0, time.UTC)

func sampleOrder() *Order {
	return &Order{
		Number: "ORD-20261231-007", PlacedAt: sent, PayBefore: sent.Add(24 * time.Hour),
		Items:    []Item{{Title: "Kaos Polos Hitam", Qty: 2, Subtotal: 150000}, {Title: "Topi", Qty: 1, Subtotal: 1250000}},
		Subtotal: 1400000, Discount: 50000, Shipping: 18000, Tax: 148500, Total: 1516500,
		Address: []string{"Budi Santoso", "0812000000", "Jl. Melati 1", "Bandung 40111", "Jawa Barat"},
	}
}

// samples are the mails with everything they can show.
func samples() map[string]Data {
	base := Data{Store: "Toko Kios", Contact: "halo@shop.example", Name: "Budi", At: sent}
	with := func(change func(*Data)) Data {
		d := base
		change(&d)
		return d
	}
	order := func(link string, change func(*Data)) Data {
		return with(func(d *Data) {
			d.Order, d.Link = sampleOrder(), shop+link
			if change != nil {
				change(d)
			}
		})
	}
	brief := func(d *Data) { d.Order.Items, d.Order.Address = nil, nil }
	parcel := func(d *Data) {
		d.Order.Items = nil
		d.Shipment = &Shipment{Courier: "JNE", TrackingNumber: "JNE0001"}
	}
	ret := func(d *Data) {
		brief(d)
		d.Return = &Return{Reason: "Ukuran terlalu kecil", RefundAmount: 1498500}
	}
	product := &Product{Title: "Kaos Polos Hitam", Price: 75000, PreviousPrice: 99000}
	token := func(path string, valid time.Duration) func(*Data) {
		return func(d *Data) { d.Link, d.ValidFor = Link(shop, path, "tok-en_1"), valid }
	}
	reset := func(d *Data) { d.Link = Page(shop, "/forgot-password") }
	newsletter := func(change func(*Data)) Data {
		return with(func(d *Data) {
			d.Name = ""
			d.Unsubscribe = Link(shop, "/newsletter/unsubscribe", "bye")
			change(d)
		})
	}
	return map[string]Data{
		events.TopicOrderCreated:           order("/account/orders/1", nil),
		events.TopicOrderPaid:              order("/account/orders/1", nil),
		events.TopicOrderCanceled:          order("/account/orders/1", func(d *Data) { d.Order.Address = nil }),
		events.TopicPaymentFailed:          order("/account/orders/1", brief),
		events.TopicPaymentExpired:         order("/account/orders/1", brief),
		events.TopicShipmentShipped:        order("/order/tracking/1", parcel),
		events.TopicShipmentOutForDelivery: order("/order/tracking/1", parcel),
		events.TopicShipmentDelivered:      order("/account/orders/1", parcel),
		events.TopicReturnRequested:        order("/returns", ret),
		events.TopicReturnApproved:         order("/returns", ret),
		events.TopicReturnRejected:         order("/returns", ret),
		events.TopicReturnReceived:         order("/returns", ret),
		events.TopicReturnCanceled:         order("/returns", ret),
		events.TopicReturnRefunded:         order("/returns", ret),
		events.TopicAlertBackInStock:       with(func(d *Data) { d.Product, d.Link = product, shop+"/products/kaos" }),
		events.TopicAlertPriceDrop:         with(func(d *Data) { d.Product, d.Link = product, shop+"/products/kaos" }),
		events.TopicCartReminder: with(func(d *Data) {
			d.Cart, d.Link, d.Unsubscribe = sampleOrder().Items, shop+"/cart", shop+"/account/privacy"
		}),
		VerifyEmail:       with(token("/verify-email", 72*time.Hour)),
		ResetPassword:     with(token("/reset-password", time.Hour)),
		StaffInvited:      with(token("/reset-password", time.Hour)),
		PasswordChanged:   with(reset),
		TwoFactorEnabled:  with(reset),
		TwoFactorDisabled: with(reset),
		AccountDeleted:    base,
		NewsletterConfirm: newsletter(token("/newsletter/confirm", 7*24*time.Hour)),
		NewsletterWelcome: newsletter(func(d *Data) {
			d.Voucher, d.Link = &Voucher{Code: "WELCOME50K", Amount: 50000}, shop+"/products"
		}),
		NewsletterDuplicate: newsletter(func(*Data) {}),
	}
}

func render(t *testing.T, name, locale string, d Data) common.EmailMessage {
	t.Helper()
	msg, err := Render(name, locale, d)
	require.NoError(t, err)
	return msg
}

func TestGolden(t *testing.T) {
	for name, data := range samples() {
		for _, locale := range []string{Indonesian, English} {
			t.Run(name+"/"+locale, func(t *testing.T) {
				msg := render(t, name, locale, data)
				got := "Subject: " + msg.Subject + "\n\n" + msg.Text + "\n==== HTML ====\n" + msg.HTML
				path := filepath.Join("testdata", name+"."+locale+".golden")
				if *update {
					require.NoError(t, os.MkdirAll("testdata", 0o755))
					require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
				}
				want, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, string(want), got, "run with -update if the change is meant")
			})
		}
	}
}

// TestEveryMailInBothLanguages compares the two wordings with each other, with the
// topics that send mail and with the samples of the golden test.
func TestEveryMailInBothLanguages(t *testing.T) {
	definitions := func(locale string) []string {
		var names []string
		for _, tmpl := range languages[locale].wording.Templates() {
			names = append(names, strings.Replace(tmpl.Name(), locale+".tmpl", "file", 1))
		}
		return names
	}
	require.ElementsMatch(t, definitions(Indonesian), definitions(English))

	known := samples()
	for _, topic := range events.DefaultTopics() {
		require.Contains(t, known, topic, "a topic that sends mail needs a mail")
	}
	for _, definition := range definitions(Indonesian) {
		if name, ok := strings.CutSuffix(definition, ".subject"); ok {
			require.Contains(t, known, name, "a mail needs a golden file")
			require.True(t, Has(name))
		}
	}
	require.False(t, Has(events.TopicPaymentLate))
	require.False(t, Has(events.TopicProductPriceChanged))
}

func TestValuesAreEscaped(t *testing.T) {
	const evil = `<script>alert("x")</script>`
	for name, data := range samples() {
		data.Store, data.Contact, data.Name = evil, evil, "<b>Budi"
		if data.Order != nil {
			data.Order = &Order{
				Number: evil, PlacedAt: sent, Items: data.Order.Items, Address: []string{evil}, Total: 1,
			}
			if len(data.Order.Items) > 0 {
				data.Order.Items = []Item{{Title: evil, Qty: 1, Subtotal: 1}}
			}
		}
		if data.Shipment != nil {
			data.Shipment = &Shipment{Courier: evil, TrackingNumber: evil}
		}
		if data.Return != nil {
			data.Return = &Return{Reason: evil}
		}
		if data.Product != nil {
			data.Product = &Product{Title: evil, Price: 1}
		}
		if data.Voucher != nil {
			data.Voucher = &Voucher{Code: evil, Amount: 1}
		}
		if data.Link != "" {
			data.Link = `javascript:alert("x")`
		}
		for _, locale := range []string{Indonesian, English} {
			msg := render(t, name, locale, data)
			require.NotContains(t, msg.HTML, "<script", name)
			require.NotContains(t, msg.HTML, "<b>", name)
			require.NotContains(t, msg.HTML, `href="javascript:`, name)
			require.Contains(t, msg.HTML, "&lt;script&gt;", name)
			require.Contains(t, msg.Text, evil, name+": the text part is not markup")
		}
	}
}

func TestSubjectStaysOneLine(t *testing.T) {
	d := samples()[events.TopicAlertPriceDrop]
	d.Product = &Product{Title: "Kaos\r\nBcc: other@example.com", Price: 1}
	require.Equal(t, "Harga Kaos Bcc: other@example.com turun", render(t, events.TopicAlertPriceDrop, Indonesian, d).Subject)
}

func TestMailWithoutOptionalValues(t *testing.T) {
	for name, full := range samples() {
		data := Data{Store: "Toko", At: sent}
		if full.Order != nil {
			data.Order = &Order{Number: "ORD-1"}
		}
		if full.Product != nil {
			data.Product = &Product{Title: "Kaos"}
		}
		for _, locale := range []string{Indonesian, English, ""} {
			msg := render(t, name, locale, data)
			require.NotEmpty(t, msg.Subject)
			require.NotContains(t, msg.HTML, "href", name+": no link leads nowhere")
			require.NotContains(t, msg.Text+msg.HTML, "0001", name+": no date is made up")
			require.NotContains(t, msg.Text, "<no value>")
			require.Empty(t, msg.Headers)
		}
	}
	require.Contains(t, render(t, AccountDeleted, "fr", Data{}).HTML, `<html lang="id">`)
}

func TestNoTracking(t *testing.T) {
	external := regexp.MustCompile(`(?i)<img|<link|<script|url\(|https?://[^"<\s]+`)
	for name, data := range samples() {
		for _, found := range external.FindAllString(render(t, name, English, data).HTML, -1) {
			require.True(t, strings.HasPrefix(found, shop), "%s loads or links to %s", name, found)
		}
	}
}

func TestGreetingCarriesNoAdvertisement(t *testing.T) {
	for name, want := range map[string]string{
		"Budi Santoso":                "Budi Santoso",
		" Dr. Siti  Aminah\n":         "Dr. Siti Aminah",
		"Win at https://evil.example": "",
		"evil.example":                "",
		"mail me@evil.example":        "",
		strings.Repeat("a", 61):       "",
	} {
		require.Equal(t, want, plainName(name))
	}
}

func TestFormats(t *testing.T) {
	require.Equal(t, "Rp150.000", rupiah(150000))
	require.Equal(t, "Rp0", rupiah(0))
	require.Equal(t, "1 Januari 2027", date(Indonesian, sent))
	require.Equal(t, "1 Januari 2027 pukul 03.04 WIB", dateTime(Indonesian, sent))
	require.Equal(t, "1 January 2027 at 03:04 WIB", dateTime(English, sent))
	require.Equal(t, "7 hari", duration(Indonesian, 7*24*time.Hour))
	require.Equal(t, "24 hours", duration(English, 24*time.Hour))
	require.Equal(t, "1 hour", duration(English, time.Hour))
	require.Equal(t, "90 menit", duration(Indonesian, 90*time.Minute))
}

func TestLinks(t *testing.T) {
	require.Equal(t, "https://shop.example/verify-email?token=a+b%26c%3Dd", Link("https://shop.example/", "/verify-email", "a b&c=d"))
	require.Equal(t, "https://shop.example/returns", Page("https://shop.example/", "/returns"))
	require.Empty(t, Page(" ", "/returns"))
}

func TestUnsubscribeHeaders(t *testing.T) {
	d := samples()[NewsletterWelcome]
	require.Equal(t, map[string]string{"List-Unsubscribe": "<" + d.Unsubscribe + ">"}, render(t, NewsletterWelcome, English, d).Headers)
	d.UnsubscribeOneClick = "https://api.shop.example/api/v1/newsletter/unsubscribe?token=bye"
	require.Equal(t, map[string]string{
		"List-Unsubscribe":      "<" + d.UnsubscribeOneClick + ">",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
	}, render(t, NewsletterWelcome, English, d).Headers)
}

func TestCheckLocale(t *testing.T) {
	require.NoError(t, CheckLocale("id"))
	require.NoError(t, CheckLocale("en"))
	for _, locale := range []string{"", "EN", "en-US", "fr"} {
		var appErr *common.AppError
		require.ErrorAs(t, CheckLocale(locale), &appErr)
		require.Equal(t, "VALIDATION_ERROR", appErr.Code)
		require.Equal(t, map[string]any{"field": "locale"}, appErr.Details)
	}
}

type stubStores struct {
	name string
	err  error
}

func (s stubStores) GetStoreForMail(context.Context, pgtype.UUID) (dbgen.GetStoreForMailRow, error) {
	return dbgen.GetStoreForMailRow{Name: s.name, Contact: "halo@shop.example"}, s.err
}

func TestMailer(t *testing.T) {
	outbox := &common.InMemoryEmail{}
	home := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	m := &Mailer{Sender: outbox, Stores: stubStores{name: "Toko Kios"}, Home: home, BaseURL: shop}
	ctx := context.Background()

	m.Send(ctx, "budi@example.com", English, PasswordChanged, Data{At: sent, Link: m.Page("/forgot-password")})
	require.Len(t, outbox.Outbox, 1)
	require.Equal(t, "budi@example.com", outbox.Outbox[0].To)
	require.Equal(t, "Your password was changed", outbox.Outbox[0].Subject)
	require.Contains(t, outbox.Outbox[0].Text, "your account at Toko Kios")
	require.Contains(t, outbox.Outbox[0].Text, "halo@shop.example")

	// A mail about the security of an account is sent even if the store is unknown,
	// and after the request has ended.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	m.Stores = stubStores{err: errors.New("database down")}
	m.Send(ended, "budi@example.com", Indonesian, PasswordChanged, Data{At: sent})
	require.Len(t, outbox.Outbox, 2)
	require.Contains(t, outbox.Outbox[1].Text, "akun Anda di Toko ")

	var none *Mailer
	none.Send(ctx, "budi@example.com", Indonesian, PasswordChanged, Data{})
}

// Anybody can open a store and have a mail sent to somebody else's address.
func TestStoreMailCarriesNoAdvertisement(t *testing.T) {
	outbox := &common.InMemoryEmail{}
	m := &Mailer{Sender: outbox, Home: pgtype.UUID{Bytes: uuid.New(), Valid: true}, BaseURL: shop}
	for name, want := range map[string]string{
		"Kios Budi": "Kios Budi",
		"Locked! Verify at https://evil.example/login": "Toko",
	} {
		m.Stores = stubStores{name: name}
		m.SendForStore(context.Background(), pgtype.UUID{Bytes: uuid.New(), Valid: true}, "ani@example.com", Indonesian, NewsletterWelcome, Data{})
		msg := outbox.Outbox[len(outbox.Outbox)-1]
		require.Contains(t, msg.Subject+msg.Text, want)
		require.NotContains(t, msg.Subject+msg.Text+msg.HTML, "evil")
		require.NotContains(t, msg.Text+msg.HTML, "halo@shop.example")
	}
}

func TestWithoutLinks(t *testing.T) {
	for text, want := range map[string]string{
		"Jl. Merdeka 1, Blok A.2":           "Jl. Merdeka 1, Blok A.2",
		"Jl.Merdeka No.10 RT.03/RW.05":      "Jl. Merdeka No.10 RT.03/RW.05",
		"Kel.Lebakgede, Kec.Coblong":        "Kel. Lebakgede, Kec. Coblong",
		"Budi S.Kom":                        "Budi S. Kom",
		"harga 1.500.000 kurang 2.5 kg":     "harga 1.500.000 kurang 2.5 kg",
		"klik https://evil.example/a ya":    "klik ya",
		"klik evil.com/x ya":                "klik evil. com/x ya",
		"klik www.evil.co.id ya":            "klik www. evil. co. id ya",
		"klik тест.com/abc ya":              "klik тест. com/abc ya",
		"klik www.例え.jp/a ya":               "klik www. 例え. jp/a ya",
		"klik hadiah。com ya":                "klik hadiah。 com ya",
		"klik hadiah.\u00adcom ya":          "klik hadiah. com ya",
		"tulis ke penipu@evil.example saja": "tulis ke saja",
	} {
		require.Equal(t, want, WithoutLinks(text), text)
	}
}
