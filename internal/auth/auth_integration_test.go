package auth

import (
	"context"
	"encoding/base32"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

const testPassword = "Correct-horse-1"

// authFixture is the service on Postgres with one account and a clock the test
// moves.
type authFixture struct {
	*testing.T
	db    *pgfixture.DB
	svc   *Service
	mail  *common.InMemoryEmail
	user  pgtype.UUID
	id    string
	email string
	now   time.Time
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	db := pgfixture.Open(t)
	outbox := &common.InMemoryEmail{}
	svc, err := NewService(Config{
		Queries: db.Q, Secret: "integration-secret",
		Mail:      &mail.Mailer{Sender: outbox, Stores: db.Q, BaseURL: "https://shop.example"},
		TwoFactor: TwoFactorConfig{Enabled: true, Key: []byte("0123456789abcdef0123456789abcdef"), Issuer: "Toko"},
	})
	require.NoError(t, err)
	f := &authFixture{T: t, db: db, svc: svc, mail: outbox, now: time.Now().UTC().Truncate(time.Second)}
	svc.WithNow(func() time.Time { return f.now })
	f.email = "auth-" + pgfixture.RandSuffix() + "@example.test"
	user, err := svc.Register(context.Background(), db.Tenant(), "Auth", f.email, testPassword, nil)
	require.NoError(t, err)
	f.id = user.ID
	f.user, err = pgUUIDFromString(user.ID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, f.user) })
	return f
}

func (f *authFixture) login() LoginResult {
	f.Helper()
	result, err := f.svc.Login(context.Background(), f.email, testPassword, "test", "203.0.113.1")
	require.NoError(f, err)
	return result
}

func (f *authFixture) count(sql string, args ...any) (n int) {
	f.Helper()
	require.NoError(f, f.db.Pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

func requireCode(t testing.TB, err error, code string) {
	t.Helper()
	var app *common.AppError
	require.True(t, errors.As(err, &app), "want %s, got %v", code, err)
	require.Equal(t, code, app.Code)
}

func TestRefreshIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("requests at the same moment share one next token", func(t *testing.T) {
		f := newAuthFixture(t)
		first := f.login().RefreshToken
		results := make([]RefreshResult, 8)
		errs := make([]error, len(results))
		var wg sync.WaitGroup
		for i := range results {
			wg.Add(1)
			go func() { defer wg.Done(); results[i], errs[i] = f.svc.Refresh(ctx, first) }()
		}
		wg.Wait()
		for i := range results {
			require.NoError(t, errs[i])
			require.NotEmpty(t, results[i].AccessToken)
			require.Equal(t, results[0].RefreshToken, results[i].RefreshToken)
			require.WithinDuration(t, results[0].RefreshExpiry, results[i].RefreshExpiry, time.Second)
		}
		require.Equal(t, 1, f.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, f.user))
		_, err := f.svc.Refresh(ctx, results[0].RefreshToken)
		require.NoError(t, err)
	})

	t.Run("a late repeat ends the session for everybody", func(t *testing.T) {
		f := newAuthFixture(t)
		first := f.login().RefreshToken
		other := f.login().RefreshToken
		second, err := f.svc.Refresh(ctx, first)
		require.NoError(t, err)

		f.now = f.now.Add(refreshGrace + time.Second)
		_, err = f.svc.Refresh(ctx, first)
		requireCode(t, err, "UNAUTHORIZED")
		_, err = f.svc.Refresh(ctx, second.RefreshToken)
		requireCode(t, err, "UNAUTHORIZED")
		_, err = f.svc.Refresh(ctx, other)
		require.NoError(t, err, "another device stays signed in")
	})

	t.Run("a repeat after the session moved on gives no refresh token", func(t *testing.T) {
		f := newAuthFixture(t)
		first := f.login().RefreshToken
		second, err := f.svc.Refresh(ctx, first)
		require.NoError(t, err)
		_, err = f.svc.Refresh(ctx, second.RefreshToken)
		require.NoError(t, err)
		again, err := f.svc.Refresh(ctx, first)
		require.NoError(t, err)
		require.NotEmpty(t, again.AccessToken)
		require.Empty(t, again.RefreshToken)
	})

	t.Run("no token outlives its session", func(t *testing.T) {
		f := newAuthFixture(t)
		first := f.login().RefreshToken
		second, err := f.svc.Refresh(ctx, first)
		require.NoError(t, err)
		require.NoError(t, f.svc.Logout(ctx, second.RefreshToken))
		for _, token := range []string{first, second.RefreshToken, "", "unknown"} {
			_, err = f.svc.Refresh(ctx, token)
			requireCode(t, err, "UNAUTHORIZED")
		}
		expiring := f.login()
		f.now = expiring.RefreshExpiry.Add(time.Second)
		_, err = f.svc.Refresh(ctx, expiring.RefreshToken)
		requireCode(t, err, "UNAUTHORIZED")
	})
}

func TestSessionListIntegration(t *testing.T) {
	ctx, f := context.Background(), newAuthFixture(t)
	older := f.login()
	f.now = f.now.Add(time.Minute)
	current := f.login()
	f.now = f.now.Add(time.Minute)
	refreshed, err := f.svc.Refresh(ctx, older.RefreshToken)
	require.NoError(t, err)

	sessions, err := f.svc.ListSessions(ctx, f.id, current.RefreshToken)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	require.False(t, sessions[0].Current)
	require.WithinDuration(t, f.now, sessions[0].LastActive, time.Second)
	require.True(t, sessions[1].Current)

	f.now = refreshed.RefreshExpiry.Add(time.Second)
	sessions, err = f.svc.ListSessions(ctx, f.id, "")
	require.NoError(t, err)
	require.Empty(t, sessions, "expired sessions are not listed")

	deleted, err := f.db.Q.PruneExpiredAuth(ctx, dbgen.PruneExpiredAuthParams{
		Now: pgTimestamp(f.now), UsedBefore: pgTimestamp(f.now), TokensBefore: pgTimestamp(f.now),
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, deleted, int64(2))
	require.Zero(t, f.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, f.user))
}

var linkToken = regexp.MustCompile(`token=([\w-]+)`)

func (f *authFixture) lastMailToken() string {
	f.Helper()
	require.NotEmpty(f, f.mail.Outbox)
	match := linkToken.FindStringSubmatch(f.mail.Outbox[len(f.mail.Outbox)-1].HTML)
	require.Len(f, match, 2)
	return match[1]
}

// lastMail returns the subject of the last mail and requires that it went to the
// account.
func (f *authFixture) lastMail() string {
	f.Helper()
	require.NotEmpty(f, f.mail.Outbox)
	last := f.mail.Outbox[len(f.mail.Outbox)-1]
	require.Equal(f, f.email, last.To)
	return last.Subject
}

func TestMailLanguageIntegration(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t)
	me, err := f.svc.Me(ctx, f.id)
	require.NoError(t, err)
	require.Equal(t, "id", me.Locale, "the default")
	require.NoError(t, f.svc.Forgot(ctx, f.email))
	require.Equal(t, "Atur ulang kata sandi Anda", f.lastMail())

	english := "en"
	updated, err := f.svc.UpdateProfile(ctx, f.id, nil, nil, &english)
	require.NoError(t, err)
	require.Equal(t, "en", updated.Locale)
	name := "Renamed"
	updated, err = f.svc.UpdateProfile(ctx, f.id, &name, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "en", updated.Locale, "a field that is not sent stays")
	require.NoError(t, f.svc.Forgot(ctx, f.email))
	require.Equal(t, "Reset your password", f.lastMail())
	require.Equal(t, "en", f.login().User.Locale)

	require.NoError(t, f.svc.Reset(ctx, f.lastMailToken(), testPassword))
	require.Equal(t, "Your password was changed", f.lastMail())

	unknown := "fr"
	_, err = f.svc.UpdateProfile(ctx, f.id, nil, nil, &unknown)
	requireCode(t, err, "VALIDATION_ERROR")
	email := "auth-" + pgfixture.RandSuffix() + "@example.test"
	_, err = f.svc.Register(ctx, f.db.Tenant(), "Auth", email, testPassword, &unknown)
	requireCode(t, err, "VALIDATION_ERROR")
	second, err := f.svc.Register(ctx, f.db.Tenant(), "Auth", email, testPassword, &english)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = f.db.Pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, second.ID) })
	require.Equal(t, "en", second.Locale)
}

func TestMailedTokensIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("a reset token works once, however many try", func(t *testing.T) {
		f := newAuthFixture(t)
		session := f.login()
		require.NoError(t, f.svc.Forgot(ctx, f.email))
		unused := f.lastMailToken()
		require.NoError(t, f.svc.Forgot(ctx, f.email))
		token := f.lastMailToken()
		require.Zero(t, f.count(`SELECT count(*) FROM password_resets WHERE token = $1`, token), "only its hash is stored")

		requireCode(t, f.svc.Reset(ctx, token, "short"), "WEAK_PASSWORD")
		errs := make([]error, 6)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = f.svc.Reset(ctx, token, "Brand-new-pass-1") }()
		}
		wg.Wait()
		succeeded := 0
		for _, err := range errs {
			if err == nil {
				succeeded++
				continue
			}
			requireCode(t, err, "INVALID_TOKEN")
		}
		require.Equal(t, 1, succeeded)
		requireCode(t, f.svc.Reset(ctx, unused, "Brand-new-pass-2"), "INVALID_TOKEN")
		_, err := f.svc.Refresh(ctx, session.RefreshToken)
		requireCode(t, err, "UNAUTHORIZED")
		_, err = f.svc.Login(ctx, f.email, "Brand-new-pass-1", "", "")
		require.NoError(t, err)
	})

	t.Run("a leaked table row is not a token", func(t *testing.T) {
		f := newAuthFixture(t)
		require.NoError(t, f.svc.Forgot(ctx, f.email))
		requireCode(t, f.svc.Reset(ctx, hashToken(f.lastMailToken()), "Brand-new-pass-1"), "INVALID_TOKEN")
	})

	t.Run("links sent before tokens were hashed still work", func(t *testing.T) {
		f := newAuthFixture(t)
		_, err := f.db.Q.CreatePasswordReset(ctx, dbgen.CreatePasswordResetParams{
			UserID: f.user, Token: "older-link-" + f.id, ExpiresAt: pgTimestamp(f.now.Add(time.Hour)),
		})
		require.NoError(t, err)
		require.NoError(t, f.svc.Reset(ctx, "older-link-"+f.id, "Brand-new-pass-1"))
	})

	t.Run("expired", func(t *testing.T) {
		f := newAuthFixture(t)
		require.NoError(t, f.svc.Forgot(ctx, f.email))
		f.now = f.now.Add(defaultResetTTL + time.Second)
		requireCode(t, f.svc.Reset(ctx, f.lastMailToken(), "Brand-new-pass-1"), "INVALID_TOKEN")
	})

	t.Run("a verification token gives the same answer until it expires", func(t *testing.T) {
		f := newAuthFixture(t)
		require.NoError(t, f.svc.SendEmailVerification(ctx, f.email))
		user, again, err := f.svc.VerifyEmail(ctx, f.lastMailToken())
		require.NoError(t, err)
		require.False(t, again)
		require.True(t, user.EmailVerified)
		same, again, err := f.svc.VerifyEmail(ctx, f.lastMailToken())
		require.NoError(t, err)
		require.True(t, again)
		require.Equal(t, user, same, "nothing changes")

		_, err = f.db.Pool.Exec(ctx, `UPDATE users SET email_verified_at = NULL WHERE id = $1`, f.user)
		require.NoError(t, err)
		_, _, err = f.svc.VerifyEmail(ctx, f.lastMailToken())
		requireCode(t, err, "INVALID_TOKEN") // it verifies an address once only
		f.confirmEmail()
		f.now = f.now.Add(emailVerificationTTL + time.Second)
		_, _, err = f.svc.VerifyEmail(ctx, f.lastMailToken())
		requireCode(t, err, "INVALID_TOKEN")
	})
}

func (f *authFixture) confirmEmail() {
	f.Helper()
	_, err := f.db.Pool.Exec(context.Background(), `UPDATE users SET email_verified_at = now() WHERE id = $1`, f.user)
	require.NoError(f, err)
}

// enableTwoFactor switches it on and returns the secret and the recovery codes.
func (f *authFixture) enableTwoFactor() ([]byte, []string) {
	f.Helper()
	ctx := context.Background()
	f.confirmEmail()
	setup, err := f.svc.SetupTwoFactor(ctx, f.id, testPassword)
	require.NoError(f, err)
	secret, err := base32.StdEncoding.DecodeString(setup.Secret)
	require.NoError(f, err)
	codes, err := f.svc.EnableTwoFactor(ctx, f.id, f.code(secret))
	require.NoError(f, err)
	require.Len(f, codes, recoveryCodeCount)
	f.now = f.now.Add(totpPeriod) // the code that enabled it is used
	return secret, codes
}

func (f *authFixture) code(secret []byte) string { return totpCode(secret, totpStep(f.now)) }

func (f *authFixture) challenge() string {
	f.Helper()
	_, err := f.svc.Login(context.Background(), f.email, testPassword, "", "")
	requireCode(f, err, "TWO_FACTOR_REQUIRED")
	var app *common.AppError
	require.True(f, errors.As(err, &app))
	return app.Details.(map[string]any)["challengeToken"].(string)
}

func TestTwoFactorIntegration(t *testing.T) {
	ctx := context.Background()
	verify := func(f *authFixture, challenge, code string) error {
		_, err := f.svc.VerifyTwoFactor(ctx, challenge, code, "", "")
		return err
	}

	t.Run("setup", func(t *testing.T) {
		f := newAuthFixture(t)
		_, err := f.svc.SetupTwoFactor(ctx, f.id, "wrong")
		requireCode(t, err, "PASSWORD_INVALID")
		_, err = f.svc.EnableTwoFactor(ctx, f.id, "123456")
		requireCode(t, err, "TWO_FACTOR_SETUP_REQUIRED")
		_, err = f.svc.SetupTwoFactor(ctx, f.id, testPassword)
		requireCode(t, err, "EMAIL_NOT_VERIFIED")
		f.confirmEmail()

		abandoned, err := f.svc.SetupTwoFactor(ctx, f.id, testPassword)
		require.NoError(t, err)
		f.login() // an unfinished setup asks for nothing
		setup, err := f.svc.SetupTwoFactor(ctx, f.id, testPassword)
		require.NoError(t, err)
		require.NotEqual(t, abandoned.Secret, setup.Secret)
		var stored []byte
		require.NoError(t, f.db.Pool.QueryRow(ctx, `SELECT secret FROM user_two_factor WHERE user_id = $1`, f.user).Scan(&stored))
		secret, _ := base32.StdEncoding.DecodeString(setup.Secret)
		require.NotContains(t, string(stored), string(secret), "the secret is stored encrypted")

		f.now = f.now.Add(twoFactorSetupTTL + time.Second)
		_, err = f.svc.EnableTwoFactor(ctx, f.id, f.code(secret))
		requireCode(t, err, "TWO_FACTOR_SETUP_REQUIRED")
	})

	t.Run("sign in with a code, once", func(t *testing.T) {
		f := newAuthFixture(t)
		secret, _ := f.enableTwoFactor()
		_, err := f.svc.SetupTwoFactor(ctx, f.id, testPassword)
		requireCode(t, err, "TWO_FACTOR_ALREADY_ENABLED")
		_, err = f.svc.Login(ctx, f.email, "wrong", "", "")
		requireCode(t, err, "INVALID_CREDENTIALS")

		challenge, code := f.challenge(), f.code(secret)
		errs := make([]error, 6)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = verify(f, challenge, code) }()
		}
		wg.Wait()
		accepted := 0
		for _, err := range errs {
			if err == nil {
				accepted++
				continue
			}
			requireCode(t, err, "TWO_FACTOR_CODE_INVALID")
		}
		require.Equal(t, 1, accepted)
		require.Equal(t, 1, f.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, f.user))
	})

	t.Run("a new password while the old one is checked", func(t *testing.T) {
		f := newAuthFixture(t)
		_, _, err := f.svc.generateRefreshToken(ctx, f.user, pgtype.Timestamptz{}, "", "")
		require.NoError(t, err)
		_, err = f.db.Pool.Exec(ctx, `UPDATE users SET tokens_valid_from = $2 WHERE id = $1`, f.user, f.now)
		require.NoError(t, err)
		_, _, err = f.svc.generateRefreshToken(ctx, f.user, pgtype.Timestamptz{}, "", "")
		require.ErrorIs(t, err, pgx.ErrNoRows)
	})
	t.Run("a new password ends a sign-in that was begun with the old one", func(t *testing.T) {
		f := newAuthFixture(t)
		secret, _ := f.enableTwoFactor()
		challenge := f.challenge()
		f.now = f.now.Add(time.Second)
		_, err := f.db.Pool.Exec(context.Background(), `UPDATE users SET tokens_valid_from = $2 WHERE email = $1`, f.email, f.now)
		require.NoError(t, err)
		requireCode(t, verify(f, challenge, f.code(secret)), "TWO_FACTOR_CHALLENGE_EXPIRED")
		require.NoError(t, verify(f, f.challenge(), f.code(secret)))
	})
	t.Run("the two kinds of token do not replace each other", func(t *testing.T) {
		f := newAuthFixture(t)
		access := f.login().AccessToken
		secret, _ := f.enableTwoFactor()
		challenge := f.challenge()
		_, _, err := f.svc.ParseAccessToken(challenge)
		requireCode(t, err, "UNAUTHORIZED")
		requireCode(t, verify(f, access, f.code(secret)), "TWO_FACTOR_CHALLENGE_EXPIRED")
		f.now = f.now.Add(twoFactorChallengeTTL + time.Second)
		requireCode(t, verify(f, challenge, f.code(secret)), "TWO_FACTOR_CHALLENGE_EXPIRED")
	})

	t.Run("recovery codes", func(t *testing.T) {
		f := newAuthFixture(t)
		secret, codes := f.enableTwoFactor()
		require.NoError(t, verify(f, f.challenge(), " "+codes[0]+" "))
		requireCode(t, verify(f, f.challenge(), codes[0]), "TWO_FACTOR_CODE_INVALID")
		status, err := f.svc.TwoFactorStatus(ctx, f.id, true)
		require.NoError(t, err)
		require.Equal(t, TwoFactorStatus{Enabled: true, Available: true, RecoveryCodesRemaining: recoveryCodeCount - 1}, status)

		renewed, err := f.svc.RenewRecoveryCodes(ctx, f.id, f.code(secret))
		require.NoError(t, err)
		requireCode(t, verify(f, f.challenge(), codes[1]), "TWO_FACTOR_CODE_INVALID")
		require.NoError(t, verify(f, f.challenge(), renewed[0]))
	})

	t.Run("too many wrong codes stop every code for a while", func(t *testing.T) {
		f := newAuthFixture(t)
		secret, codes := f.enableTwoFactor()
		challenge := f.challenge()
		errs := make([]error, maxTwoFactorFailures+5)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = verify(f, challenge, "wrong") }()
		}
		wg.Wait()
		looked := 0
		for _, err := range errs {
			var app *common.AppError
			require.True(t, errors.As(err, &app))
			if app.Code == "TWO_FACTOR_CODE_INVALID" {
				looked++
			}
		}
		require.Equal(t, maxTwoFactorFailures, looked)
		requireCode(t, verify(f, challenge, f.code(secret)), "RATE_LIMIT_EXCEEDED")
		requireCode(t, verify(f, challenge, codes[0]), "RATE_LIMIT_EXCEEDED")
		f.now = f.now.Add(twoFactorFailureWindow + time.Second)
		require.NoError(t, verify(f, f.challenge(), f.code(secret)))
	})

	t.Run("disable", func(t *testing.T) {
		f := newAuthFixture(t)
		secret, codes := f.enableTwoFactor()
		requireCode(t, f.svc.DisableTwoFactor(ctx, f.id, "wrong", codes[0]), "PASSWORD_INVALID")
		requireCode(t, f.svc.DisableTwoFactor(ctx, f.id, testPassword, "wrong"), "TWO_FACTOR_CODE_INVALID")
		require.Equal(t, "Verifikasi dua langkah aktif", f.lastMail())
		require.NoError(t, f.svc.DisableTwoFactor(ctx, f.id, testPassword, f.code(secret)))
		require.Equal(t, "Verifikasi dua langkah dimatikan", f.lastMail())
		require.Zero(t, f.count(`SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`, f.user))
		f.login()
		requireCode(t, f.svc.DisableTwoFactor(ctx, f.id, testPassword, "123456"), "TWO_FACTOR_NOT_ENABLED")
	})

	t.Run("a reset password does not switch it off", func(t *testing.T) {
		f := newAuthFixture(t)
		f.enableTwoFactor()
		require.NoError(t, f.svc.Forgot(ctx, f.email))
		require.NoError(t, f.svc.Reset(ctx, f.lastMailToken(), "Brand-new-pass-1"))
		_, err := f.svc.Login(ctx, f.email, "Brand-new-pass-1", "", "")
		requireCode(t, err, "TWO_FACTOR_REQUIRED")
	})
}

// A referral code never changes the outcome or the answer of a registration.
func TestRegisterWithReferralCode(t *testing.T) {
	f := newAuthFixture(t)
	store := f.db.Tenant()
	type call struct {
		tenant, user pgtype.UUID
		code         string
	}
	var got []call
	h := &Handler{Service: f.svc, RecordReferral: func(_ context.Context, tenantID, userID pgtype.UUID, code string) {
		got = append(got, call{tenantID, userID, code})
	}}
	register := func(field string) web.Response {
		email := "auth-" + pgfixture.RandSuffix() + "@example.test"
		t.Cleanup(func() { _, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM users WHERE email = $1`, email) })
		res := web.Do(t, http.HandlerFunc(h.Register), web.Caller{Tenant: store}, http.MethodPost, "/auth/register", `{"name":"New","email":"`+email+`","password":"`+testPassword+`"`+field+`}`)
		require.Equal(t, http.StatusCreated, res.Status, field+": "+res.Raw)
		return res
	}
	plain := register("").Get(t, "data").(map[string]any)
	require.Empty(t, got)
	res := register(`,"referralCode":"ABCDEFGH"`).Get(t, "data").(map[string]any)
	require.Len(t, got, 1)
	require.Equal(t, call{store, got[0].user, "ABCDEFGH"}, got[0])
	require.Equal(t, res["id"], got[0].user.String())
	require.Equal(t, slices.Sorted(maps.Keys(plain)), slices.Sorted(maps.Keys(res)), "the answer says nothing about the code")
	for _, malformed := range []string{`123`, `null`, `["ABCDEFGH"]`, `{"a":1}`, `true`} {
		register(`,"referralCode":` + malformed)
	}
	require.Len(t, got, 1)
	h.RecordReferral = nil
	register(`,"referralCode":"ABCDEFGH"`)
}
