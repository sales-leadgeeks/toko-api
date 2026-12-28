package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/lestrrat-go/jwx/v2/jwt"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	db "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
)

const (
	twoFactorSetupTTL     = 15 * time.Minute
	twoFactorChallengeTTL = 5 * time.Minute
	// After maxTwoFactorFailures wrong codes, no code is looked at until the window
	// has passed.
	maxTwoFactorFailures   = 10
	twoFactorFailureWindow = 15 * time.Minute
	recoveryCodeCount      = 10
)

// TwoFactorConfig configures two-factor sign-in for staff.
type TwoFactorConfig struct {
	// Enabled lets staff switch it on for their account (STAFF_2FA_ENABLED).
	// Accounts that already use it keep needing a code when it is off.
	Enabled bool
	// Key encrypts the stored secrets (AES-256, 32 bytes).
	Key []byte
	// Issuer is the name an authenticator app shows.
	Issuer string
}

type twoFactorStore interface {
	GetTwoFactor(context.Context, pgtype.UUID) (db.UserTwoFactor, error)
	StartTwoFactorSetup(context.Context, db.StartTwoFactorSetupParams) (pgtype.UUID, error)
	BeginTwoFactorAttempt(context.Context, db.BeginTwoFactorAttemptParams) (db.UserTwoFactor, error)
	AcceptTwoFactorStep(context.Context, db.AcceptTwoFactorStepParams) (int64, error)
	ResetTwoFactorFailures(context.Context, pgtype.UUID) error
	DeleteTwoFactor(context.Context, pgtype.UUID) error
	DeleteRecoveryCodes(context.Context, pgtype.UUID) error
	InsertRecoveryCodes(context.Context, db.InsertRecoveryCodesParams) error
	UseRecoveryCode(context.Context, db.UseRecoveryCodeParams) (int64, error)
	CountRecoveryCodes(context.Context, pgtype.UUID) (int64, error)
}

// TwoFactorStatus is the answer of GET /auth/2fa.
type TwoFactorStatus struct {
	Enabled                bool  `json:"enabled"`
	Available              bool  `json:"available"`
	RecoveryCodesRemaining int64 `json:"recoveryCodesRemaining"`
}

// TwoFactorSetup is shown once, to add the account to an authenticator app.
type TwoFactorSetup struct {
	Secret     string    `json:"secret"`
	OTPAuthURL string    `json:"otpauthUrl"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func twoFactorError(status int, code, message string) error {
	return common.NewAppError(code, message, status, nil)
}

func errTwoFactorCode() error {
	return twoFactorError(http.StatusBadRequest, "TWO_FACTOR_CODE_INVALID", "the code is not valid")
}

func errTwoFactorNotEnabled() error {
	return twoFactorError(http.StatusConflict, "TWO_FACTOR_NOT_ENABLED", "two-factor sign-in is not enabled")
}

// TwoFactorEnabled reports whether staff can switch two-factor sign-in on.
func (s *Service) TwoFactorEnabled() bool { return s.twoFactor.Enabled }

// TwoFactorStatus reports the state of an account. staff tells whether the caller
// may switch it on.
func (s *Service) TwoFactorStatus(ctx context.Context, userID string, staff bool) (TwoFactorStatus, error) {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return TwoFactorStatus{}, common.ErrUnauthorized()
	}
	status := TwoFactorStatus{Available: staff && s.twoFactor.Enabled}
	record, err := s.loadTwoFactor(ctx, id)
	if err != nil || record == nil || !record.EnabledAt.Valid {
		return status, err
	}
	status.Enabled = true
	status.RecoveryCodesRemaining, err = s.queries.CountRecoveryCodes(ctx, id)
	return status, err
}

func (s *Service) loadTwoFactor(ctx context.Context, id pgtype.UUID) (*db.UserTwoFactor, error) {
	record, err := s.queries.GetTwoFactor(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load two-factor: %w", err)
	}
	return &record, nil
}

// SetupTwoFactor creates a new secret. It takes effect once EnableTwoFactor gets
// a code made with it.
func (s *Service) SetupTwoFactor(ctx context.Context, userID, password string) (TwoFactorSetup, error) {
	user, err := s.confirmPassword(ctx, userID, password)
	if err != nil {
		return TwoFactorSetup{}, err
	}
	if !user.EmailVerifiedAt.Valid {
		// Whoever owns the address could never sign in again if somebody else did this.
		return TwoFactorSetup{}, twoFactorError(http.StatusConflict, "EMAIL_NOT_VERIFIED", "confirm your email address first")
	}
	secret := make([]byte, totpSecretSize)
	if _, err := rand.Read(secret); err != nil {
		return TwoFactorSetup{}, err
	}
	sealed, err := s.sealSecret(user.ID, secret)
	if err != nil {
		return TwoFactorSetup{}, err
	}
	expires := s.now().Add(twoFactorSetupTTL)
	if _, err := s.queries.StartTwoFactorSetup(ctx, db.StartTwoFactorSetupParams{UserID: user.ID, Secret: sealed, SetupExpiresAt: pgTimestamp(expires)}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TwoFactorSetup{}, twoFactorError(http.StatusConflict, "TWO_FACTOR_ALREADY_ENABLED", "two-factor sign-in is already enabled")
		}
		return TwoFactorSetup{}, fmt.Errorf("start two-factor setup: %w", err)
	}
	return TwoFactorSetup{
		Secret: totpEncoding.EncodeToString(secret), OTPAuthURL: otpauthURL(s.twoFactor.Issuer, user.Email, secret), ExpiresAt: expires.UTC(),
	}, nil
}

// EnableTwoFactor switches it on with the first code and returns the recovery
// codes, which are never shown again.
func (s *Service) EnableTwoFactor(ctx context.Context, userID, code string) ([]string, error) {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return nil, common.ErrUnauthorized()
	}
	record, err := s.loadTwoFactor(ctx, id)
	switch {
	case err != nil:
		return nil, err
	case record != nil && record.EnabledAt.Valid:
		return nil, twoFactorError(http.StatusConflict, "TWO_FACTOR_ALREADY_ENABLED", "two-factor sign-in is already enabled")
	case record == nil || s.now().After(record.SetupExpiresAt.Time):
		return nil, twoFactorError(http.StatusConflict, "TWO_FACTOR_SETUP_REQUIRED", "start the setup again")
	}
	if err := s.checkTOTP(ctx, id, code); err != nil {
		return nil, err
	}
	s.twoFactorNotice(ctx, id, mail.TwoFactorEnabled)
	return s.newRecoveryCodes(ctx, id)
}

func (s *Service) twoFactorNotice(ctx context.Context, id pgtype.UUID, notice string) {
	user, err := s.queries.GetUserByID(ctx, id)
	if err != nil {
		zerolog.Ctx(ctx).Error().Err(err).Str("mail", notice).Msg("auth: account not loaded, email not sent")
		return
	}
	s.securityNotice(ctx, user.Name, user.Email, user.Locale, notice)
}

// RenewRecoveryCodes replaces all recovery codes.
func (s *Service) RenewRecoveryCodes(ctx context.Context, userID, code string) ([]string, error) {
	id, err := s.requireTwoFactor(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.checkTOTP(ctx, id, code); err != nil {
		return nil, err
	}
	return s.newRecoveryCodes(ctx, id)
}

// DisableTwoFactor switches it off. It takes the password and a code.
func (s *Service) DisableTwoFactor(ctx context.Context, userID, password, code string) error {
	id, err := s.requireTwoFactor(ctx, userID)
	if err != nil {
		return err
	}
	if _, err := s.confirmPassword(ctx, userID, password); err != nil {
		return err
	}
	if err := s.checkCode(ctx, id, code); err != nil {
		return err
	}
	if err := s.queries.DeleteTwoFactor(ctx, id); err != nil {
		return err
	}
	s.twoFactorNotice(ctx, id, mail.TwoFactorDisabled)
	return nil
}

func (s *Service) requireTwoFactor(ctx context.Context, userID string) (pgtype.UUID, error) {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return id, common.ErrUnauthorized()
	}
	record, err := s.loadTwoFactor(ctx, id)
	if err != nil {
		return id, err
	}
	if record == nil || !record.EnabledAt.Valid {
		return id, errTwoFactorNotEnabled()
	}
	return id, nil
}

// challengeTwoFactor returns nil for an account without two-factor sign-in, and
// otherwise the 401 that asks for a code.
func (s *Service) challengeTwoFactor(ctx context.Context, id pgtype.UUID) error {
	record, err := s.loadTwoFactor(ctx, id)
	if err != nil || record == nil || !record.EnabledAt.Valid {
		return err
	}
	expires := s.now().Add(twoFactorChallengeTTL)
	token, err := jwt.NewBuilder().Subject(uuidString(id)).Issuer(s.issuer).Audience([]string{s.challengeAudience()}).
		IssuedAt(s.now()).Expiration(expires).Build()
	if err != nil {
		return err
	}
	signed, err := jwt.Sign(token, jwt.WithKey(s.signer, s.secret))
	if err != nil {
		return err
	}
	return &common.AppError{
		HTTPStatus: http.StatusUnauthorized, Code: "TWO_FACTOR_REQUIRED", Message: "two-factor code required",
		Details: map[string]any{"challengeToken": string(signed), "expiresAt": expires.UTC(), "methods": []string{"totp", "recovery_code"}},
	}
}

// challengeAudience differs from the audience of access tokens, so neither token
// is accepted in place of the other.
func (s *Service) challengeAudience() string { return s.audience + "/two-factor" }

// VerifyTwoFactor finishes a sign-in that was answered with TWO_FACTOR_REQUIRED.
func (s *Service) VerifyTwoFactor(ctx context.Context, challenge, code, userAgent, ip string) (LoginResult, error) {
	expired := twoFactorError(http.StatusUnauthorized, "TWO_FACTOR_CHALLENGE_EXPIRED", "sign in again")
	token, err := jwt.ParseString(strings.TrimSpace(challenge), jwt.WithKey(s.signer, s.secret), jwt.WithIssuer(s.issuer),
		jwt.WithAudience(s.challengeAudience()), jwt.WithClock(jwt.ClockFunc(s.now)))
	if err != nil {
		return LoginResult{}, expired
	}
	id, err := s.requireTwoFactor(ctx, token.Subject())
	if err != nil {
		if common.IsAppError(err) {
			return LoginResult{}, expired
		}
		return LoginResult{}, err
	}
	user, err := s.queries.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return LoginResult{}, expired
	}
	if err != nil {
		return LoginResult{}, fmt.Errorf("load user: %w", err)
	}
	if token.IssuedAt().Before(user.TokensValidFrom.Time) {
		return LoginResult{}, expired // the password it came from is no longer valid
	}
	if err := s.checkCode(ctx, id, code); err != nil {
		return LoginResult{}, err
	}
	return s.startSession(ctx, id, user.TokensValidFrom, convertUserFromGet(user), userAgent, ip)
}

// checkCode accepts a six-digit code or a recovery code, each once.
func (s *Service) checkCode(ctx context.Context, id pgtype.UUID, code string) error {
	if len(digits(code)) == 6 && len(normaliseRecoveryCode(code)) == 6 {
		return s.checkTOTP(ctx, id, code)
	}
	if _, err := s.beginAttempt(ctx, id); err != nil {
		return err
	}
	used, err := s.queries.UseRecoveryCode(ctx, db.UseRecoveryCodeParams{UserID: id, CodeHash: s.hashRecoveryCode(id, code)})
	if err != nil {
		return fmt.Errorf("use recovery code: %w", err)
	}
	if used == 0 {
		return errTwoFactorCode()
	}
	return s.queries.ResetTwoFactorFailures(ctx, id)
}

func (s *Service) checkTOTP(ctx context.Context, id pgtype.UUID, code string) error {
	record, err := s.beginAttempt(ctx, id)
	if err != nil {
		return err
	}
	secret, err := s.openSecret(id, record.Secret)
	if err != nil {
		return err
	}
	step, ok := matchTOTP(secret, digits(code), s.now())
	if !ok {
		return errTwoFactorCode()
	}
	accepted, err := s.queries.AcceptTwoFactorStep(ctx, db.AcceptTwoFactorStepParams{Step: step, Now: pgTimestamp(s.now()), UserID: id})
	if err != nil {
		return fmt.Errorf("accept two-factor code: %w", err)
	}
	if accepted == 0 { // this code was used before
		return errTwoFactorCode()
	}
	return nil
}

func (s *Service) beginAttempt(ctx context.Context, id pgtype.UUID) (db.UserTwoFactor, error) {
	now := s.now()
	record, err := s.queries.BeginTwoFactorAttempt(ctx, db.BeginTwoFactorAttemptParams{
		WindowStart: pgTimestamp(now.Add(-twoFactorFailureWindow)), Now: pgTimestamp(now), UserID: id, MaxFailures: maxTwoFactorFailures,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return record, &common.AppError{
			HTTPStatus: http.StatusTooManyRequests, Code: "RATE_LIMIT_EXCEEDED", Message: "too many wrong codes, please try again later",
			Details: map[string]any{"retryAfter": int(twoFactorFailureWindow.Seconds())},
		}
	}
	if err != nil {
		return record, fmt.Errorf("begin two-factor attempt: %w", err)
	}
	return record, nil
}

func (s *Service) confirmPassword(ctx context.Context, userID, password string) (db.GetUserByEmailRow, error) {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return db.GetUserByEmailRow{}, common.ErrUnauthorized()
	}
	profile, err := s.queries.GetUserByID(ctx, id)
	var user db.GetUserByEmailRow
	if err == nil {
		user, err = s.queries.GetUserByEmail(ctx, profile.Email)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetUserByEmailRow{}, common.ErrUnauthorized()
	}
	if err != nil {
		return db.GetUserByEmailRow{}, fmt.Errorf("load user: %w", err)
	}
	if len(password) <= maxPasswordLen {
		matches, err := checkPassword(ctx, password, user.PasswordHash)
		if err != nil {
			return db.GetUserByEmailRow{}, err
		}
		if matches {
			return user, nil
		}
	}
	return db.GetUserByEmailRow{}, twoFactorError(http.StatusBadRequest, "PASSWORD_INVALID", "the password is not correct")
}

var recoveryEncoding = base32.NewEncoding("abcdefghjkmnpqrstuvwxyz23456789" + "0").WithPadding(base32.NoPadding)

func (s *Service) newRecoveryCodes(ctx context.Context, id pgtype.UUID) ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	hashes := make([]string, recoveryCodeCount)
	for i := range codes {
		var raw [10]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		text := recoveryEncoding.EncodeToString(raw[:])
		codes[i] = text[:4] + "-" + text[4:8] + "-" + text[8:12] + "-" + text[12:]
		hashes[i] = s.hashRecoveryCode(id, codes[i])
	}
	if err := s.queries.DeleteRecoveryCodes(ctx, id); err != nil {
		return nil, fmt.Errorf("delete recovery codes: %w", err)
	}
	if err := s.queries.InsertRecoveryCodes(ctx, db.InsertRecoveryCodesParams{UserID: id, CodeHashes: hashes}); err != nil {
		return nil, fmt.Errorf("store recovery codes: %w", err)
	}
	return codes, nil
}

func (s *Service) hashRecoveryCode(id pgtype.UUID, code string) string {
	mac := hmac.New(sha256.New, s.twoFactor.Key)
	_, _ = mac.Write(append(id.Bytes[:], normaliseRecoveryCode(code)...))
	return hex.EncodeToString(mac.Sum(nil))
}

// sealSecret encrypts a secret for one user: it cannot be moved to another row.
func (s *Service) sealSecret(id pgtype.UUID, secret []byte) ([]byte, error) {
	aead, err := s.secretCipher()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, secret, id.Bytes[:]), nil
}

func (s *Service) openSecret(id pgtype.UUID, sealed []byte) ([]byte, error) {
	aead, err := s.secretCipher()
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("auth: stored two-factor secret is too short")
	}
	secret, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], id.Bytes[:])
	if err != nil {
		return nil, fmt.Errorf("auth: open two-factor secret (is TWO_FACTOR_ENCRYPTION_KEY unchanged?): %w", err)
	}
	return secret, nil
}

func (s *Service) secretCipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.twoFactor.Key)
	if err != nil {
		return nil, fmt.Errorf("auth: two-factor encryption key: %w", err)
	}
	return cipher.NewGCM(block)
}

func digits(code string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, code)
}

func normaliseRecoveryCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(code)))
}
