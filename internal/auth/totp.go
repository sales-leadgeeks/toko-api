package auth

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238: authenticator apps support SHA-1 only
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

const (
	totpPeriod     = 30 * time.Second
	totpSecretSize = 20
	// totpDrift accepts the steps next to the current one, for clocks that are a
	// little off.
	totpDrift = 1
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpStep(at time.Time) int64 { return at.Unix() / int64(totpPeriod/time.Second) }

// totpCode is the six-digit code of a time step (RFC 4226, RFC 6238).
func totpCode(secret []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	_, _ = mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}

// matchTOTP returns the time step a code belongs to.
func matchTOTP(secret []byte, code string, now time.Time) (int64, bool) {
	current := totpStep(now)
	matched, ok := int64(0), false
	for step := current - totpDrift; step <= current+totpDrift; step++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 {
			matched, ok = step, true
		}
	}
	return matched, ok
}

// otpauthURL is what an authenticator app reads from the QR code.
func otpauthURL(issuer, account string, secret []byte) string {
	query := url.Values{
		"secret": {totpEncoding.EncodeToString(secret)}, "issuer": {issuer},
		"algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"},
	}
	return "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?" + query.Encode()
}
