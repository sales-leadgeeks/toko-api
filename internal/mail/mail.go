// Package mail renders the mail customers receive, in Indonesian and English.
//
// The wording is in templates/id.tmpl and templates/en.tmpl, one subject, body
// and button per mail. The two layouts turn it into an HTML and a plain-text
// part. The wording is rendered as plain text and escaped by the HTML layout, so
// a value can never become markup.
package mail

import (
	"embed"
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"regexp"
	"strings"
	texttemplate "text/template"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/noah-isme/backend-toko/internal/common"
)

// Languages of a mail. Indonesian is the default.
const (
	Indonesian = "id"
	English    = "en"
)

// Mail that requests cause directly. The mail of a domain event has the name of
// its topic (internal/events).
const (
	VerifyEmail         = "account.verify_email"
	ResetPassword       = "account.reset_password" //nolint:gosec // the name of a mail
	StaffInvited        = "account.staff_invited"
	PasswordChanged     = "account.password_changed"
	TwoFactorEnabled    = "account.two_factor_enabled"
	TwoFactorDisabled   = "account.two_factor_disabled"
	AccountDeleted      = "account.deleted"
	NewsletterConfirm   = "newsletter.confirm"
	NewsletterWelcome   = "newsletter.welcome"
	NewsletterDuplicate = "newsletter.already_subscribed"
)

// Data is what a mail shows. The layouts leave out what is empty.
type Data struct {
	Store   string // name of the store
	Contact string // address for questions
	Name    string // name of the recipient
	At      time.Time
	Link    string // target of the button
	// ValidFor is how long the link works.
	ValidFor time.Duration

	Order    *Order
	Shipment *Shipment
	Return   *Return
	Product  *Product
	Voucher  *Voucher
	Cart     []Item // what a cart reminder shows

	// Unsubscribe is the page that ends a newsletter subscription or the reminders.
	// UnsubscribeOneClick is the API address a mail program posts to (RFC 8058).
	Unsubscribe         string
	UnsubscribeOneClick string
}

// Order is the order a mail is about. Amounts are rupiah.
type Order struct {
	Number    string
	PlacedAt  time.Time
	PayBefore time.Time
	Items     []Item
	Subtotal  int64
	Discount  int64
	Shipping  int64
	Tax       int64
	Total     int64
	Address   []string
	// Settled: the customer has the money of a cancelled order already.
	Settled bool
}

// Item is one line of an order.
type Item struct {
	Title    string
	Qty      int32
	Subtotal int64
}

// Shipment is the parcel of an order.
type Shipment struct {
	Courier        string
	TrackingNumber string
}

// Return is the return of an order.
type Return struct {
	Reason       string
	RefundAmount int64
}

// Product is the product of an alert.
type Product struct {
	Title         string
	Price         int64
	PreviousPrice int64
}

// Voucher is a voucher given in a mail.
type Voucher struct {
	Code   string
	Amount int64
}

//go:embed templates
var files embed.FS

type language struct {
	wording *texttemplate.Template
	html    *htmltemplate.Template
	text    *texttemplate.Template
}

var languages = map[string]language{Indonesian: load(Indonesian), English: load(English)}

func load(locale string) language {
	formats := formatsOf(locale)
	wording := texttemplate.Must(texttemplate.New(locale).Funcs(formats).ParseFS(files, "templates/"+locale+".tmpl"))
	formats["label"] = func(name string) (string, error) { return execute(wording, "label."+name, nil) }
	return language{
		wording: wording,
		html:    htmltemplate.Must(htmltemplate.New("layout.html.tmpl").Funcs(formats).ParseFS(files, "templates/layout.html.tmpl")),
		text:    texttemplate.Must(texttemplate.New("layout.txt.tmpl").Funcs(formats).ParseFS(files, "templates/layout.txt.tmpl")),
	}
}

// CheckLocale returns a 400 VALIDATION_ERROR for a language there is no mail in.
func CheckLocale(locale string) error {
	if _, ok := languages[locale]; !ok {
		return common.ErrValidation("locale", "locale must be id or en")
	}
	return nil
}

// Has reports whether there is a mail with this name.
func Has(name string) bool {
	return languages[Indonesian].wording.Lookup(name+".subject") != nil
}

// view is what the layouts render.
type view struct {
	Data
	Locale     string
	Subject    string
	Paragraphs []string
	Button     string
}

// Render builds a mail in the given language, or in Indonesian when there is none
// in that language. The caller sets the recipient.
func Render(name, locale string, d Data) (common.EmailMessage, error) {
	lang, ok := languages[locale]
	if !ok {
		locale, lang = Indonesian, languages[Indonesian]
	}
	d.Name = plainName(d.Name)
	v := view{Data: d, Locale: locale}

	var err error
	if v.Subject, err = execute(lang.wording, name+".subject", d); err != nil {
		return common.EmailMessage{}, fmt.Errorf("mail %s: %w", name, err)
	}
	v.Subject = oneLine(v.Subject)
	body, err := execute(lang.wording, name+".body", d)
	if err != nil {
		return common.EmailMessage{}, fmt.Errorf("mail %s: %w", name, err)
	}
	for _, paragraph := range strings.Split(body, "\n\n") {
		if paragraph = oneLine(paragraph); paragraph != "" {
			v.Paragraphs = append(v.Paragraphs, paragraph)
		}
	}
	if d.Link != "" && lang.wording.Lookup(name+".button") != nil {
		if v.Button, err = execute(lang.wording, name+".button", d); err != nil {
			return common.EmailMessage{}, fmt.Errorf("mail %s: %w", name, err)
		}
	}

	msg := common.EmailMessage{Subject: v.Subject, Headers: unsubscribeHeaders(d)}
	var html, text strings.Builder
	if err := lang.html.Execute(&html, v); err != nil {
		return common.EmailMessage{}, fmt.Errorf("mail %s: html: %w", name, err)
	}
	if err := lang.text.Execute(&text, v); err != nil {
		return common.EmailMessage{}, fmt.Errorf("mail %s: text: %w", name, err)
	}
	msg.HTML, msg.Text = html.String(), text.String()
	return msg, nil
}

// unsubscribeHeaders let mail programs show their own unsubscribe button. Only
// the API address accepts the one-click request; the page needs the visitor.
func unsubscribeHeaders(d Data) map[string]string {
	switch {
	case d.UnsubscribeOneClick != "":
		return map[string]string{
			"List-Unsubscribe":      "<" + d.UnsubscribeOneClick + ">",
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		}
	case d.Unsubscribe != "":
		return map[string]string{"List-Unsubscribe": "<" + d.Unsubscribe + ">"}
	}
	return nil
}

// Page is the address of a storefront page. Without a base URL it is empty, and
// the mail has no button: nobody can follow a relative link in a mail.
func Page(baseURL, path string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ""
	}
	return base + path
}

// Link is the address of a storefront page that takes a token. Without a base URL
// it stays relative, so that the token is at least readable.
func Link(baseURL, path, token string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + path + "?token=" + url.QueryEscape(token)
}

const maxPlainName = 60

var looksLikeAddress = regexp.MustCompile(`[/@]|[.。．｡]\S`)

// plainName drops names of people and stores that mail programs would turn into a link.
// Anybody can register somebody else's address, so a name must not carry an
// advertisement.
func plainName(name string) string {
	name = oneLine(name)
	if utf8.RuneCountInString(name) > maxPlainName || looksLikeAddress.MatchString(name) {
		return ""
	}
	return name
}

var (
	link = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://\S*|\S*@\S*`)
	// linkDot is the dot of evil.example, and that of Jl.Merdeka, which must stay readable.
	linkDot = regexp.MustCompile(`([.。．｡])(\p{L})`)
)

// WithoutLinks changes a text so that mail programs find no link in it. It is for texts
// that anybody can have sent to somebody else, such as an address of a delivery.
func WithoutLinks(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) { // invisible: a soft hyphen can hide the dot from linkDot
			return -1
		}
		return r
	}, s)
	return oneLine(linkDot.ReplaceAllString(link.ReplaceAllString(s, " "), "$1 $2"))
}

func execute(t *texttemplate.Template, name string, data any) (string, error) {
	var out strings.Builder
	err := t.ExecuteTemplate(&out, name, data)
	return out.String(), err
}

// oneLine joins the words of s with single spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
