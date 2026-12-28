package newsletter

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

// newConfirmToken returns a random token and the hash that is stored.
func newConfirmToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, common.Sha256Hex(token), nil
}

// UnsubscribeKey derives the key of unsubscribe tokens from the secret of the API.
func UnsubscribeKey(secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("newsletter-unsubscribe"))
	return mac.Sum(nil)
}

// An unsubscribe token is the store, the subscriber and a signature over both. It
// names the store itself, because mail programs post it without our headers. It
// never expires: people look for the link in old mail.
const idsLength = 32

func (s *Service) unsubscribeToken(tenantID, subscriberID pgtype.UUID) string {
	ids := append(append(make([]byte, 0, idsLength+sha256.Size), tenantID.Bytes[:]...), subscriberID.Bytes[:]...)
	return base64.RawURLEncoding.EncodeToString(append(ids, s.sign(ids)...))
}

func (s *Service) readUnsubscribeToken(token string) (tenantID, subscriberID pgtype.UUID, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != idsLength+sha256.Size || !hmac.Equal(raw[idsLength:], s.sign(raw[:idsLength])) {
		return tenantID, subscriberID, false
	}
	tenantID.Valid, subscriberID.Valid = true, true
	copy(tenantID.Bytes[:], raw[:16])
	copy(subscriberID.Bytes[:], raw[16:idsLength])
	return tenantID, subscriberID, true
}

func (s *Service) sign(ids []byte) []byte {
	mac := hmac.New(sha256.New, s.Key)
	_, _ = mac.Write(ids)
	return mac.Sum(nil)
}
