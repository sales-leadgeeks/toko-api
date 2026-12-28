package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	netmail "net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jws"
	"github.com/lestrrat-go/jwx/v2/jwt"

	"github.com/noah-isme/backend-toko/internal/common"
	db "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
)

const (
	defaultAccessTTL  = 15 * time.Minute
	defaultRefreshTTL = 24 * time.Hour
	defaultResetTTL   = 24 * time.Hour
	// Verification links are longer-lived than reset links: users often confirm
	// their address days after signing up.
	emailVerificationTTL = 72 * time.Hour

	minPasswordLen = 8
	// maxPasswordLen bounds the work of hashing a password.
	maxPasswordLen        = 200
	passwordLengthMessage = "password must have 8 to 200 characters"
)

// QueryStore is the database surface used by authentication. Keeping this
// interface local prevents unrelated generated queries from breaking auth
// tests whenever another feature adds a SQL query.
type QueryStore interface {
	CreateEmailVerification(context.Context, db.CreateEmailVerificationParams) (db.EmailVerification, error)
	CreatePasswordReset(context.Context, db.CreatePasswordResetParams) (db.PasswordReset, error)
	CreateSession(context.Context, db.CreateSessionParams) (db.Session, error)
	CreateUser(context.Context, db.CreateUserParams) (db.CreateUserRow, error)
	DeleteSession(context.Context, pgtype.UUID) error
	DeleteSessionByToken(context.Context, string) error
	DeleteSessionsByUser(context.Context, pgtype.UUID) error
	GetUsedSessionToken(context.Context, db.GetUsedSessionTokenParams) (db.GetUsedSessionTokenRow, error)
	GetUserByEmail(context.Context, string) (db.GetUserByEmailRow, error)
	GetUserByID(context.Context, pgtype.UUID) (db.GetUserByIDRow, error)
	ListSessions(context.Context, db.ListSessionsParams) ([]db.Session, error)
	VerifyUserEmail(context.Context, db.VerifyUserEmailParams) (db.VerifyUserEmailRow, error)
	GetUserVerifiedBy(context.Context, db.GetUserVerifiedByParams) (db.GetUserVerifiedByRow, error)
	RotateSessionToken(context.Context, db.RotateSessionTokenParams) (db.RotateSessionTokenRow, error)
	ResetPassword(context.Context, db.ResetPasswordParams) (db.ResetPasswordRow, error)
	HasSessionFrom(context.Context, db.HasSessionFromParams) (bool, error)
	UpdateUserProfile(context.Context, db.UpdateUserProfileParams) (db.UpdateUserProfileRow, error)
	twoFactorStore
}

// Service coordinates authentication, password management, and session persistence.
type Service struct {
	queries    QueryStore
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	resetTTL   time.Duration
	now        func() time.Time
	signer     jwa.SignatureAlgorithm
	validator  TokenValidator
	issuer     string
	audience   string
	clockSkew  time.Duration
	twoFactor  TwoFactorConfig
	mail       *mail.Mailer
	mayMail    func(ctx context.Context, template, to string) bool

	refuseSample bool
}

// Config configures the auth service.
type Config struct {
	Queries         QueryStore
	Secret          string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	ResetTokenTTL   time.Duration
	Issuer          string
	Audience        string
	ClockSkew       time.Duration
	TwoFactor       TwoFactorConfig
	// Mail sends account mail. Nil sends none.
	Mail *mail.Mailer
	// MayMail, when set, is asked before a link is mailed to an address that nobody has
	// confirmed. When it refuses, nothing is sent, and nobody is told.
	MayMail func(ctx context.Context, template, to string) bool
	// RefuseSamplePassword keeps the accounts for development from signing in.
	RefuseSamplePassword bool
}

// User represents a safe subset of the user model returned to clients.
type User struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Email string   `json:"email"`
	Phone string   `json:"phone,omitempty"`
	Roles []string `json:"roles"`
	// Role and Permissions describe the caller's role in the resolved tenant.
	// They are set by GET /auth/me only (absent from login/register).
	Role          string    `json:"role,omitempty"`
	Permissions   *[]string `json:"permissions,omitempty"`
	EmailVerified bool      `json:"emailVerified"`
	// Locale is the language of the user's mail: "id" or "en".
	Locale    string    `json:"locale"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// LoginResult bundles token material returned after a successful login.
type LoginResult struct {
	User          User      `json:"user"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token"`
	AccessExpiry  time.Time `json:"access_expires_at"`
	RefreshExpiry time.Time `json:"refresh_expires_at"`
}

// RefreshResult represents the outcome of a refresh operation.
type RefreshResult struct {
	AccessToken   string    `json:"access_token"`
	AccessExpiry  time.Time `json:"access_expires_at"`
	RefreshToken  string    `json:"refresh_token"`
	RefreshExpiry time.Time `json:"refresh_expires_at"`
}

// SessionInfo represents a user session.
type SessionInfo struct {
	ID         string    `json:"id"`
	Device     string    `json:"device"`
	IPAddress  string    `json:"ipAddress"`
	Location   string    `json:"location,omitempty"`
	LastActive time.Time `json:"lastActive"`
	Current    bool      `json:"current"`
}

// NewService constructs a Service instance with sane defaults.
func NewService(cfg Config) (*Service, error) {
	if cfg.Queries == nil {
		return nil, errors.New("auth: queries is required")
	}
	mayMail := cfg.MayMail
	if mayMail == nil {
		mayMail = func(context.Context, string, string) bool { return true }
	}
	secret := strings.TrimSpace(cfg.Secret)
	if secret == "" {
		return nil, errors.New("auth: secret is required")
	}
	accessTTL := cfg.AccessTokenTTL
	if accessTTL <= 0 {
		accessTTL = defaultAccessTTL
	}
	refreshTTL := cfg.RefreshTokenTTL
	if refreshTTL <= 0 {
		refreshTTL = defaultRefreshTTL
	}
	resetTTL := cfg.ResetTokenTTL
	if resetTTL <= 0 {
		resetTTL = defaultResetTTL
	}

	issuer := strings.TrimSpace(cfg.Issuer)
	if issuer == "" {
		issuer = "backend-toko"
	}
	audience := strings.TrimSpace(cfg.Audience)
	if audience == "" {
		audience = "toko-frontend"
	}
	clockSkew := cfg.ClockSkew
	if clockSkew < 0 {
		clockSkew = 0
	}

	return &Service{
		queries:    cfg.Queries,
		secret:     []byte(secret),
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		resetTTL:   resetTTL,
		now:        time.Now,
		signer:     jwa.HS256,
		validator: TokenValidator{
			Issuer:    issuer,
			Audience:  audience,
			ClockSkew: clockSkew,
			Algorithm: jwa.HS256,
		},
		issuer:       issuer,
		audience:     audience,
		clockSkew:    clockSkew,
		twoFactor:    cfg.TwoFactor,
		mail:         cfg.Mail,
		mayMail:      mayMail,
		refuseSample: cfg.RefuseSamplePassword,
	}, nil
}

// WithNow allows tests to override the time provider.
func (s *Service) WithNow(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

// The longest values of an account.
const (
	maxName  = 200
	maxPhone = 50
	maxEmail = 254
)

// Register creates a customer of a store. locale is the language of the user's mail;
// nil means the default.
func (s *Service) Register(ctx context.Context, tenantID pgtype.UUID, name, email, password string, locale *string) (User, error) {
	if strings.TrimSpace(name) == "" {
		return User{}, common.NewAppError("VALIDATION_ERROR", "name is required", httpStatusBadRequest, nil)
	}
	if err := common.CheckLength("name", name, maxName); err != nil {
		return User{}, err
	}
	if len(email) > maxEmail {
		return User{}, common.NewAppError("VALIDATION_ERROR", "email is not valid", httpStatusBadRequest, nil)
	}
	normalizedEmail := strings.TrimSpace(strings.ToLower(email))
	if normalizedEmail == "" {
		return User{}, common.NewAppError("VALIDATION_ERROR", "email is required", httpStatusBadRequest, nil)
	}
	// Nothing but an address: "a <b@example.com>" would be another account for each a,
	// with mail to the same person.
	if parsed, err := netmail.ParseAddress(normalizedEmail); err != nil || parsed.Address != normalizedEmail {
		return User{}, common.NewAppError("VALIDATION_ERROR", "email is not valid", httpStatusBadRequest, nil)
	}
	if len(password) < minPasswordLen || len(password) > maxPasswordLen {
		return User{}, common.NewAppError("VALIDATION_ERROR", passwordLengthMessage, httpStatusBadRequest, nil)
	}
	mailLocale, err := optionalLocale(locale)
	if err != nil {
		return User{}, err
	}

	hash, err := hashPassword(ctx, password)
	if err != nil {
		return User{}, err
	}

	created, err := s.queries.CreateUser(ctx, db.CreateUserParams{
		Name:         strings.TrimSpace(name),
		Email:        normalizedEmail,
		PasswordHash: hash,
		Locale:       mailLocale,
		TenantID:     tenantID,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return User{}, common.NewAppError("EMAIL_ALREADY_USED", "email is already registered", httpStatusConflict, err)
		}
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return User{}, common.ErrBadRequest("unknown store")
		}
		return User{}, fmt.Errorf("create user: %w", err)
	}

	return convertCreateUserRow(created), nil
}

// Login verifies credentials and issues new JWT/refresh token pair.
func (s *Service) Login(ctx context.Context, email, password, userAgent, ip string) (LoginResult, error) {
	normalizedEmail := strings.TrimSpace(strings.ToLower(email))
	if normalizedEmail == "" || password == "" || len(password) > maxPasswordLen {
		return LoginResult{}, errInvalidCredentials()
	}

	dbUser, err := s.queries.GetUserByEmail(ctx, normalizedEmail)
	known := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return LoginResult{}, fmt.Errorf("load user: %w", err)
	}
	hash := dbUser.PasswordHash
	if !known {
		hash = placeholderHash() // the same work as for a known account
	}
	matches, err := checkPassword(ctx, password, hash)
	if err != nil {
		return LoginResult{}, err
	}
	if !known || !matches || s.refuseSample && hash == sampleHash {
		return LoginResult{}, errInvalidCredentials()
	}
	if err := s.challengeTwoFactor(ctx, dbUser.ID); err != nil {
		return LoginResult{}, err
	}
	return s.startSession(ctx, dbUser.ID, dbUser.TokensValidFrom, convertUserModel(dbUser), userAgent, ip)
}

// SignedInFrom reports whether the account has a session that began at this address.
func (s *Service) SignedInFrom(ctx context.Context, email, ip string) bool {
	if ip == "" {
		return false
	}
	known, err := s.queries.HasSessionFrom(ctx, db.HasSessionFromParams{Email: strings.TrimSpace(strings.ToLower(email)), Ip: ip, Now: pgTimestamp(s.now())})
	return err == nil && known
}

func errInvalidCredentials() error {
	return common.NewAppError(CodeInvalidCredentials, "invalid email or password", httpStatusUnauthorized, nil)
}

// CodeInvalidCredentials answers a sign-in with a wrong address or password.
const CodeInvalidCredentials = "INVALID_CREDENTIALS"

// startSession issues the tokens of a user who has passed every sign-in step.
// validFrom is what the account had when the password was checked: when a new password has
// come between, there is no session.
func (s *Service) startSession(ctx context.Context, id pgtype.UUID, validFrom pgtype.Timestamptz, user User, userAgent, ip string) (LoginResult, error) {
	userID := uuidString(id)
	if userID == "" {
		return LoginResult{}, errors.New("auth: invalid user identifier")
	}

	accessToken, accessExpiry, err := s.signAccessToken(userID)
	if err != nil {
		return LoginResult{}, fmt.Errorf("sign access token: %w", err)
	}

	refreshToken, refreshExpiry, err := s.generateRefreshToken(ctx, id, validFrom, userAgent, ip)
	if errors.Is(err, pgx.ErrNoRows) {
		return LoginResult{}, errInvalidCredentials()
	}
	if err != nil {
		return LoginResult{}, fmt.Errorf("generate refresh token: %w", err)
	}

	return LoginResult{
		User:          user,
		AccessToken:   accessToken,
		RefreshToken:  refreshToken,
		AccessExpiry:  accessExpiry,
		RefreshExpiry: refreshExpiry,
	}, nil
}

// Logout revokes the refresh token.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	token := strings.TrimSpace(refreshToken)
	if token == "" {
		return nil
	}
	return s.queries.DeleteSessionByToken(ctx, hashRefreshToken(token))
}

// LogoutAll revokes all refresh tokens for a user.
func (s *Service) LogoutAll(ctx context.Context, userID string) error {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	return s.queries.DeleteSessionsByUser(ctx, id)
}

// Me fetches the current authenticated user.
func (s *Service) Me(ctx context.Context, userID string) (User, error) {
	if strings.TrimSpace(userID) == "" {
		return User{}, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return User{}, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	dbUser, err := s.queries.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	if err != nil {
		// Not a 401: the storefront would sign the customer out.
		return User{}, fmt.Errorf("load user: %w", err)
	}
	return convertUserFromGet(dbUser), nil
}

func optionalLocale(locale *string) (pgtype.Text, error) {
	if locale == nil {
		return pgtype.Text{}, nil
	}
	return pgtype.Text{String: *locale, Valid: true}, mail.CheckLocale(*locale)
}

// UpdateProfile applies partial edits to the caller's own profile. Nil fields
// are left untouched so a client can send just the field it changed.
func (s *Service) UpdateProfile(ctx context.Context, userID string, name, phone, locale *string) (User, error) {
	if strings.TrimSpace(userID) == "" {
		return User{}, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return User{}, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}

	params := db.UpdateUserProfileParams{ID: id}
	if name != nil {
		trimmed := strings.TrimSpace(*name)
		if trimmed == "" {
			return User{}, common.NewAppError("VALIDATION_ERROR", "name cannot be empty", httpStatusBadRequest, nil)
		}
		if err := common.CheckLength("name", trimmed, maxName); err != nil {
			return User{}, err
		}
		params.Name = pgtype.Text{String: trimmed, Valid: true}
	}
	if phone != nil {
		if err := common.CheckLength("phone", *phone, maxPhone); err != nil {
			return User{}, err
		}
		// An empty string is a deliberate "clear my phone number".
		params.Phone = pgtype.Text{String: strings.TrimSpace(*phone), Valid: true}
	}
	if params.Locale, err = optionalLocale(locale); err != nil {
		return User{}, err
	}

	updated, err := s.queries.UpdateUserProfile(ctx, params)
	if err != nil {
		return User{}, fmt.Errorf("update profile: %w", err)
	}
	return convertUpdateProfileRow(updated), nil
}

// SendEmailVerification issues a single-use verification token and mails it.
// It never reveals whether the address belongs to a registered account.
func (s *Service) SendEmailVerification(ctx context.Context, email string) error {
	normalizedEmail := strings.TrimSpace(strings.ToLower(email))
	if normalizedEmail == "" {
		return nil
	}

	user, err := s.queries.GetUserByEmail(ctx, normalizedEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	if user.EmailVerifiedAt.Valid {
		// Already verified — nothing to send, and saying so would leak state.
		return nil
	}

	if !s.mayMail(ctx, mail.VerifyEmail, user.Email) {
		return nil
	}
	token, err := generateToken(32)
	if err != nil {
		return fmt.Errorf("generate verification token: %w", err)
	}

	if _, err := s.queries.CreateEmailVerification(ctx, db.CreateEmailVerificationParams{
		UserID:    user.ID,
		Token:     hashToken(token),
		ExpiresAt: pgTimestamp(s.now().Add(emailVerificationTTL)),
	}); err != nil {
		return fmt.Errorf("create email verification: %w", err)
	}

	s.mail.Send(ctx, user.Email, user.Locale, mail.VerifyEmail, mail.Data{
		Name: user.Name, Link: s.mail.TokenLink("/verify-email", token), ValidFor: emailVerificationTTL,
	})
	return nil
}

// VerifyEmail consumes a verification token and marks the address verified. The same
// token again finds the same user until it expires; again tells.
func (s *Service) VerifyEmail(ctx context.Context, token string) (user User, again bool, err error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return User{}, false, common.NewAppError("INVALID_TOKEN", "invalid or expired token", httpStatusBadRequest, nil)
	}

	hash, raw := storedToken(trimmed)
	updated, err := s.queries.VerifyUserEmail(ctx, db.VerifyUserEmailParams{Now: pgTimestamp(s.now()), TokenHash: hash, RawToken: raw})
	if errors.Is(err, pgx.ErrNoRows) {
		var before db.GetUserVerifiedByRow
		before, err = s.queries.GetUserVerifiedBy(ctx, db.GetUserVerifiedByParams{Now: pgTimestamp(s.now()), TokenHash: hash, RawToken: raw})
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, false, common.NewAppError("INVALID_TOKEN", "invalid or expired token", httpStatusBadRequest, nil)
		}
		updated, again = db.VerifyUserEmailRow(before), true
	}
	if err != nil {
		return User{}, false, fmt.Errorf("verify email: %w", err)
	}
	return convertMarkVerifiedRow(updated), again, nil
}

// Forgot creates a password reset token and mails it.
func (s *Service) Forgot(ctx context.Context, email string) error {
	return s.mailReset(ctx, email, mail.ResetPassword)
}

// InviteStaff mails a link to choose a password to somebody who was made staff. The
// password they had no longer works (rbac.StaffHandler).
func (s *Service) InviteStaff(ctx context.Context, email string) error {
	return s.mailReset(ctx, email, mail.StaffInvited)
}

func (s *Service) mailReset(ctx context.Context, email, template string) error {
	normalizedEmail := strings.TrimSpace(strings.ToLower(email))
	if normalizedEmail == "" {
		return nil
	}

	user, err := s.queries.GetUserByEmail(ctx, normalizedEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // do not disclose whether the email exists
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}

	if s.refuseSample && user.PasswordHash == sampleHash {
		return nil // nobody of the shop reads the mail of these addresses
	}

	if template == mail.ResetPassword && !user.EmailVerifiedAt.Valid && !s.mayMail(ctx, template, user.Email) {
		return nil
	}
	token, err := generateToken(32)
	if err != nil {
		return fmt.Errorf("generate reset token: %w", err)
	}
	expiresAt := s.now().Add(s.resetTTL)

	if _, err := s.queries.CreatePasswordReset(ctx, db.CreatePasswordResetParams{
		UserID:    user.ID,
		Token:     hashToken(token),
		ExpiresAt: pgTimestamp(expiresAt),
	}); err != nil {
		return fmt.Errorf("create password reset: %w", err)
	}

	// The storefront route is /reset-password; /reset does not exist and would
	// land the recipient on a 404.
	s.mail.Send(ctx, user.Email, user.Locale, template, mail.Data{
		Name: user.Name, Link: s.mail.TokenLink("/reset-password", token), ValidFor: s.resetTTL,
	})
	return nil
}

// securityNotice tells the owner of an account about a change that matters for its
// security. It is always sent; no preference switches it off.
func (s *Service) securityNotice(ctx context.Context, name, to, locale, notice string) {
	s.mail.Send(ctx, to, locale, notice, mail.Data{Name: name, At: s.now(), Link: s.mail.Page("/forgot-password")})
}

// Reset validates the provided token and updates the user's password.
func (s *Service) Reset(ctx context.Context, token, newPassword string) error {
	trimmedToken := strings.TrimSpace(token)
	if trimmedToken == "" {
		return common.NewAppError("INVALID_TOKEN", "invalid or expired token", httpStatusBadRequest, nil)
	}
	if len(newPassword) < minPasswordLen || len(newPassword) > maxPasswordLen {
		return common.NewAppError("WEAK_PASSWORD", passwordLengthMessage, httpStatusBadRequest, nil)
	}
	hash, err := hashPassword(ctx, newPassword)
	if err != nil {
		return err
	}

	tokenHash, raw := storedToken(trimmedToken)
	user, err := s.queries.ResetPassword(ctx, db.ResetPasswordParams{Now: pgTimestamp(s.now()), TokenHash: tokenHash, RawToken: raw, PasswordHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		return common.NewAppError("INVALID_TOKEN", "invalid or expired token", httpStatusBadRequest, nil)
	}
	if err != nil {
		return fmt.Errorf("reset password: %w", err)
	}
	s.securityNotice(ctx, user.Name, user.Email, user.Locale, mail.PasswordChanged)
	return nil
}

// ParseAccessToken validates an access token and returns the subject (user ID).
func (s *Service) ParseAccessToken(token string) (userID string, issued time.Time, err error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return "", time.Time{}, common.NewAppError("UNAUTHORIZED", "missing token", httpStatusUnauthorized, nil)
	}
	algorithm, err := extractTokenAlgorithm(trimmed)
	if err != nil {
		return "", time.Time{}, common.NewAppError("UNAUTHORIZED", "invalid token", httpStatusUnauthorized, err)
	}
	if s.validator.Algorithm != "" && algorithm != s.validator.Algorithm {
		return "", time.Time{}, common.NewAppError("UNAUTHORIZED", "invalid token", httpStatusUnauthorized, fmt.Errorf("unexpected token algorithm %s", algorithm))
	}
	parsed, err := jwt.ParseString(trimmed, jwt.WithKey(algorithm, s.secret))
	if err != nil {
		return "", time.Time{}, common.NewAppError("UNAUTHORIZED", "invalid token", httpStatusUnauthorized, err)
	}
	if err := s.validator.Validate(parsed, algorithm, s.now()); err != nil {
		return "", time.Time{}, common.NewAppError("UNAUTHORIZED", "invalid token", httpStatusUnauthorized, err)
	}
	return parsed.Subject(), parsed.IssuedAt(), nil
}

func extractTokenAlgorithm(token string) (jwa.SignatureAlgorithm, error) {
	message, err := jws.ParseString(token)
	if err != nil {
		return "", err
	}
	signatures := message.Signatures()
	if len(signatures) == 0 {
		return "", errors.New("auth: token contains no signatures")
	}
	var algorithm jwa.SignatureAlgorithm
	for _, sig := range signatures {
		headers := sig.ProtectedHeaders()
		if headers == nil {
			return "", errors.New("auth: token missing protected headers")
		}
		alg := headers.Algorithm()
		if alg == "" {
			return "", errors.New("auth: token missing algorithm")
		}
		if alg == jwa.NoSignature {
			return "", errors.New("auth: token uses none algorithm")
		}
		if algorithm == "" {
			algorithm = alg
		} else if algorithm != alg {
			return "", fmt.Errorf("auth: mixed token algorithms detected")
		}
	}
	return algorithm, nil
}

func (s *Service) signAccessToken(userID string) (string, time.Time, error) {
	now := s.now()
	expiresAt := now.Add(s.accessTTL)
	builder := jwt.NewBuilder().
		Subject(userID).
		Issuer(s.issuer).
		Audience([]string{s.audience}).
		IssuedAt(now).
		NotBefore(now.Add(-s.clockSkew)).
		Expiration(expiresAt)
	token, err := builder.Build()
	if err != nil {
		return "", time.Time{}, err
	}
	signed, err := jwt.Sign(token, jwt.WithKey(s.signer, s.secret))
	if err != nil {
		return "", time.Time{}, err
	}
	return string(signed), expiresAt, nil
}

func (s *Service) generateRefreshToken(ctx context.Context, userID pgtype.UUID, validFrom pgtype.Timestamptz, userAgent, ip string) (string, time.Time, error) {
	if !userID.Valid {
		return "", time.Time{}, errors.New("auth: invalid user identifier")
	}
	token, hashed, expiresAt, err := s.newRefreshToken()
	if err != nil {
		return "", time.Time{}, err
	}
	if _, err := s.queries.CreateSession(ctx, db.CreateSessionParams{
		UserID:       userID,
		RefreshToken: hashed,
		UserAgent:    pgText(common.Truncate(userAgent, 500)),
		Ip:           pgText(ip),
		ExpiresAt:    pgTimestamp(expiresAt),
		ValidFrom:    validFrom,
	}); err != nil {
		return "", time.Time{}, err
	}
	return token, expiresAt, nil
}

func (s *Service) newRefreshToken() (string, string, time.Time, error) {
	token, err := generateToken(48)
	if err != nil {
		return "", "", time.Time{}, err
	}
	expiresAt := s.now().Add(s.refreshTTL)
	return token, hashRefreshToken(token), expiresAt, nil
}

func generateToken(length int) (string, error) {
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashRefreshToken(token string) string { return hashToken(token) }

// hashToken is how every token that was handed out is stored. The tokens are
// random, so a plain hash is enough.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// storedToken returns the two forms a mailed token can have in the database: its
// hash, and the token itself for links sent before tokens were hashed. Text that
// looks like a hash has no second form, so a stored hash is never a valid token.
func storedToken(token string) (hash, raw string) {
	if _, err := hex.DecodeString(token); err != nil {
		raw = token
	}
	return hashToken(token), raw
}

// newUser builds the API user model from the columns every user-returning query
// selects. sqlc emits a distinct row struct per query, so the shared assembly
// lives here rather than being repeated per converter.
func newUser(
	id pgtype.UUID,
	name, email string,
	phone pgtype.Text,
	roles []string,
	locale string,
	emailVerifiedAt, createdAt, updatedAt pgtype.Timestamptz,
) User {
	return User{
		ID:            uuidString(id),
		Name:          name,
		Email:         email,
		Phone:         phone.String,
		Roles:         roles,
		EmailVerified: emailVerifiedAt.Valid,
		Locale:        locale,
		CreatedAt:     toTime(createdAt),
		UpdatedAt:     toTime(updatedAt),
	}
}

func convertCreateUserRow(u db.CreateUserRow) User {
	return newUser(u.ID, u.Name, u.Email, u.Phone, u.Roles, u.Locale, u.EmailVerifiedAt, u.CreatedAt, u.UpdatedAt)
}

func convertUserModel(u db.GetUserByEmailRow) User {
	return newUser(u.ID, u.Name, u.Email, u.Phone, u.Roles, u.Locale, u.EmailVerifiedAt, u.CreatedAt, u.UpdatedAt)
}

func convertUserFromGet(u db.GetUserByIDRow) User {
	return newUser(u.ID, u.Name, u.Email, u.Phone, u.Roles, u.Locale, u.EmailVerifiedAt, u.CreatedAt, u.UpdatedAt)
}

func convertUpdateProfileRow(u db.UpdateUserProfileRow) User {
	return newUser(u.ID, u.Name, u.Email, u.Phone, u.Roles, u.Locale, u.EmailVerifiedAt, u.CreatedAt, u.UpdatedAt)
}

func convertMarkVerifiedRow(u db.VerifyUserEmailRow) User {
	return newUser(u.ID, u.Name, u.Email, u.Phone, u.Roles, u.Locale, u.EmailVerifiedAt, u.CreatedAt, u.UpdatedAt)
}

func pgUUIDFromString(value string) (pgtype.UUID, error) {
	var id pgtype.UUID
	if err := id.Scan(value); err != nil {
		return pgtype.UUID{}, err
	}
	return id, nil
}

func uuidString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	u, err := uuid.FromBytes(id.Bytes[:])
	if err != nil {
		return ""
	}
	return u.String()
}

func pgText(value string) pgtype.Text {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: trimmed, Valid: true}
}

func pgTimestamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func toTime(ts pgtype.Timestamptz) time.Time {
	if !ts.Valid {
		return time.Time{}
	}
	return ts.Time
}

const httpStatusBadRequest = 400
const httpStatusUnauthorized = 401
const httpStatusConflict = 409
