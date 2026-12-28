package mail

import (
	"fmt"
	"strings"
	"time"

	"github.com/noah-isme/backend-toko/internal/money"
)

// jakarta is UTC+7 all year. A fixed zone needs no time zone files on the server.
var jakarta = time.FixedZone("WIB", 7*60*60)

var months = map[string][12]string{
	Indonesian: {"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"},
	English:    {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
}

// formatsOf returns the functions the templates of one language use.
func formatsOf(locale string) map[string]any {
	return map[string]any{
		"rupiah":   rupiah,
		"date":     func(t time.Time) string { return date(locale, t) },
		"datetime": func(t time.Time) string { return dateTime(locale, t) },
		"duration": func(d time.Duration) string { return duration(locale, d) },
	}
}

// rupiah renders 150000 as Rp150.000.
func rupiah(amount int64) string {
	return strings.Replace(money.Format("IDR", amount), "Rp ", "Rp", 1)
}

func date(locale string, t time.Time) string {
	t = t.In(jakarta)
	return fmt.Sprintf("%d %s %d", t.Day(), months[locale][t.Month()-1], t.Year())
}

func dateTime(locale string, t time.Time) string {
	layout := " pukul 15.04 WIB"
	if locale == English {
		layout = " at 15:04 WIB"
	}
	return date(locale, t) + t.In(jakarta).Format(layout)
}

// duration renders whole days, hours or minutes, whichever fits.
func duration(locale string, d time.Duration) string {
	n, id, en := int(d/time.Minute), "menit", "minute"
	switch {
	case d > 72*time.Hour && d%(24*time.Hour) == 0:
		n, id, en = int(d/(24*time.Hour)), "hari", "day"
	case d >= time.Hour && d%time.Hour == 0:
		n, id, en = int(d/time.Hour), "jam", "hour"
	}
	if locale != English {
		return fmt.Sprintf("%d %s", n, id)
	}
	if n != 1 {
		en += "s"
	}
	return fmt.Sprintf("%d %s", n, en)
}
