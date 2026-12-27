package loyalty

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// person is what tells two customers apart, in a form that can be compared.
type person struct {
	email     string
	phones    map[string]bool // never holds ""
	addresses []address
	// shipsTo is the address of each order in the store.
	shipsTo map[pgtype.UUID]address
}

// address is a street with its number, and where it is.
type address struct{ street, city, postalCode string }

// person reads the contact details of a customer: the account, the saved addresses
// and the orders in the store.
func (a *account) person(ctx context.Context, tenantID, userID pgtype.UUID) (person, error) {
	out := person{phones: map[string]bool{}, shipsTo: map[pgtype.UUID]address{}}
	user, err := a.q.GetReferralPerson(ctx, userID)
	if err != nil {
		return out, fmt.Errorf("load customer: %w", err)
	}
	out.email = normaliseEmail(user.Email)
	used, err := a.q.ListUsedAddresses(ctx, dbgen.ListUsedAddressesParams{UserID: userID, TenantID: tenantID})
	if err != nil {
		return out, fmt.Errorf("load addresses: %w", err)
	}
	phones := []string{user.Phone}
	for _, row := range used {
		phones = append(phones, row.Phone)
		place := address{normaliseWords(row.Line1 + " " + row.Line2), normaliseWords(row.City), normaliseWords(row.PostalCode)}
		out.addresses = append(out.addresses, place)
		if row.OrderID.Valid {
			out.shipsTo[row.OrderID] = place
		}
	}
	for _, phone := range phones {
		if key := normalisePhone(phone); key != "" {
			out.phones[key] = true
		}
	}
	return out, nil
}

// same reports whether two addresses are one place. City names are written in many
// ways and postcodes are often missing, so one of them is enough.
func (a address) same(b address) bool {
	return a.street != "" && a.street == b.street &&
		(a.city == b.city || (a.postalCode != "" && a.postalCode == b.postalCode))
}

func overlap(a, b map[string]bool) bool {
	for key := range a {
		if b[key] {
			return true
		}
	}
	return false
}

// normaliseEmail returns the mailbox an address delivers to: the part after a plus
// is a tag, and Gmail ignores dots.
func normaliseEmail(raw string) string {
	local, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), "@")
	if name, _, tagged := strings.Cut(local, "+"); tagged && name != "" {
		local = name
	}
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		local = strings.ReplaceAll(local, ".", "")
	}
	return local + "@" + domain
}

// normalisePhone returns the digits of a number without the country code, so that
// 0812, +62 812 and 62-812 are the same. What is too short to be a number is "".
func normalisePhone(raw string) string {
	digits := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, raw)
	digits = strings.TrimPrefix(digits, "00")
	digits = strings.TrimPrefix(digits, "62")
	digits = strings.TrimLeft(digits, "0")
	if len(digits) < 8 {
		return ""
	}
	return digits
}

// addressWords are the ways to write one word of an address. Words that map to
// nothing are left out.
var addressWords = map[string]string{
	"jl": "jalan", "jln": "jalan", "gg": "gang", "blk": "blok", "perum": "perumahan", "kav": "kavling",
	"no": "", "nomor": "", "nomer": "", "kota": "", "kabupaten": "", "kab": "",
}

// normaliseWords returns a text without case, punctuation, spaces and spelling
// differences. Two numbers next to each other stay apart: 1/2 is not 12.
func normaliseWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	key := ""
	for _, word := range words {
		if replacement, known := addressWords[word]; known {
			word = replacement
		}
		word = strings.TrimLeft(word, "0")
		if endsInDigit(key) && word != "" && unicode.IsDigit(rune(word[0])) {
			key += "/"
		}
		key += word
	}
	return key
}

func endsInDigit(s string) bool { return s != "" && s[len(s)-1] >= '0' && s[len(s)-1] <= '9' }
