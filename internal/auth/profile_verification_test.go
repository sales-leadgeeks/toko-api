package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// seedUser registers a user directly in the fake store and returns its id.
func seedUser(t *testing.T, queries *fakeQueries, email string) string {
	t.Helper()
	userID := uuid.New()
	pgID, _ := pgUUIDFromString(userID.String())
	now := time.Now()
	user := dbgen.User{
		ID:           pgID,
		Name:         "Profile User",
		Email:        email,
		PasswordHash: "unused",
		Roles:        []string{"user"},
		CreatedAt:    pgTimestamp(now),
		UpdatedAt:    pgTimestamp(now),
	}
	queries.usersByEmail[email] = user
	queries.usersByID[userID.String()] = user
	return userID.String()
}

func newTestHandler(t *testing.T, queries *fakeQueries, mailer common.EmailSender) *Handler {
	t.Helper()
	svc, err := NewService(Config{
		Queries:         queries,
		Secret:          "test-secret",
		AccessTokenTTL:  time.Minute,
		RefreshTokenTTL: time.Hour,
		ResetTokenTTL:   time.Hour,
		Mail:            &mail.Mailer{Sender: mailer, BaseURL: "https://example.com"},
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return &Handler{
		Service:               svc,
		RefreshCookieName:     "rt",
		RefreshCookieSameSite: http.SameSiteLaxMode,
	}
}

func decodeUserData(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var wrapper struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapper); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, body)
	}
	return wrapper.Data
}

func TestUpdateProfileUpdatesNameAndPhone(t *testing.T) {
	queries := newFakeQueries()
	userID := seedUser(t, queries, "profile@example.com")
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})

	body := bytes.NewBufferString(`{"name":"Budi Santoso","phone":"08123456789"}`)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me", body)
	req = req.WithContext(common.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()

	handler.UpdateProfile(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeUserData(t, rec.Body.Bytes())
	if data["name"] != "Budi Santoso" {
		t.Fatalf("name not updated: %v", data["name"])
	}
	if data["phone"] != "08123456789" {
		t.Fatalf("phone not updated: %v", data["phone"])
	}
}

func TestUpdateProfileLeavesOmittedFieldsUntouched(t *testing.T) {
	queries := newFakeQueries()
	userID := seedUser(t, queries, "partial@example.com")
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})

	// First set a phone number.
	first := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me",
		bytes.NewBufferString(`{"phone":"0811111111"}`))
	first = first.WithContext(common.WithUserID(first.Context(), userID))
	handler.UpdateProfile(httptest.NewRecorder(), first)

	// Then change only the name; the phone must survive.
	second := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me",
		bytes.NewBufferString(`{"name":"Only Name"}`))
	second = second.WithContext(common.WithUserID(second.Context(), userID))
	rec := httptest.NewRecorder()
	handler.UpdateProfile(rec, second)

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeUserData(t, rec.Body.Bytes())
	if data["name"] != "Only Name" {
		t.Fatalf("name not updated: %v", data["name"])
	}
	if data["phone"] != "0811111111" {
		t.Fatalf("omitted phone should be preserved, got %v", data["phone"])
	}
}

func TestUpdateProfileRejectsEmptyPayload(t *testing.T) {
	queries := newFakeQueries()
	userID := seedUser(t, queries, "empty@example.com")
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me", bytes.NewBufferString(`{}`))
	req = req.WithContext(common.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()

	handler.UpdateProfile(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty payload, got %d", rec.Code)
	}
}

func TestUpdateProfileRequiresAuthenticatedUser(t *testing.T) {
	queries := newFakeQueries()
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me",
		bytes.NewBufferString(`{"name":"Nobody"}`))
	rec := httptest.NewRecorder()

	handler.UpdateProfile(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without user context, got %d", rec.Code)
	}
}

func TestEmailVerificationFlow(t *testing.T) {
	queries := newFakeQueries()
	mailer := &common.InMemoryEmail{}
	userID := seedUser(t, queries, "verify@example.com")
	handler := newTestHandler(t, queries, mailer)

	// Request a verification email.
	resendReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/email/resend",
		bytes.NewBufferString(`{"email":"verify@example.com"}`))
	resendRec := httptest.NewRecorder()
	handler.ResendVerification(resendRec, resendReq)

	if resendRec.Code != http.StatusOK {
		t.Fatalf("unexpected resend status: %d body=%s", resendRec.Code, resendRec.Body.String())
	}
	if len(mailer.Outbox) != 1 {
		t.Fatalf("expected one verification email, got %d", len(mailer.Outbox))
	}
	token := extractTokenFromEmail(mailer.Outbox[0].HTML)
	if token == "" {
		t.Fatalf("expected verification token in email body")
	}

	// Consume the token.
	payload, _ := json.Marshal(map[string]string{"token": token})
	verifyRec := httptest.NewRecorder()
	handler.VerifyEmail(verifyRec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/verify", bytes.NewBuffer(payload)))

	if verifyRec.Code != http.StatusOK {
		t.Fatalf("unexpected verify status: %d body=%s", verifyRec.Code, verifyRec.Body.String())
	}

	// The user must now read back as verified.
	meUser, err := handler.Service.Me(common.WithUserID(t.Context(), userID), userID)
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	if !meUser.EmailVerified {
		t.Fatalf("expected emailVerified to be true after verification")
	}

	// The same token must not work twice.
	replayRec := httptest.NewRecorder()
	handler.VerifyEmail(replayRec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/verify", bytes.NewBuffer(payload)))
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("expected replayed token to be rejected, got %d", replayRec.Code)
	}
}

func TestVerifyEmailRejectsUnknownToken(t *testing.T) {
	queries := newFakeQueries()
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})

	rec := httptest.NewRecorder()
	handler.VerifyEmail(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/verify", bytes.NewBufferString(`{"token":"not-a-real-token"}`)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown token, got %d", rec.Code)
	}
}

func TestResendVerificationHidesUnknownEmails(t *testing.T) {
	queries := newFakeQueries()
	mailer := &common.InMemoryEmail{}
	handler := newTestHandler(t, queries, mailer)

	rec := httptest.NewRecorder()
	handler.ResendVerification(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/resend", bytes.NewBufferString(`{"email":"ghost@example.com"}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 to avoid disclosing account existence, got %d", rec.Code)
	}
	if len(mailer.Outbox) != 0 {
		t.Fatalf("expected no email for unknown address, got %d", len(mailer.Outbox))
	}
}

func TestResendVerificationSkipsAlreadyVerifiedUsers(t *testing.T) {
	queries := newFakeQueries()
	mailer := &common.InMemoryEmail{}
	userID := seedUser(t, queries, "done@example.com")

	// Mark the seeded user verified up front.
	verified := queries.usersByID[userID]
	verified.EmailVerifiedAt = pgTimestamp(time.Now())
	queries.store(verified)

	handler := newTestHandler(t, queries, mailer)
	rec := httptest.NewRecorder()
	handler.ResendVerification(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/resend", bytes.NewBufferString(`{"email":"done@example.com"}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rec.Code)
	}
	if len(mailer.Outbox) != 0 {
		t.Fatalf("expected no email for already-verified user, got %d", len(mailer.Outbox))
	}
}

func TestVerificationEmailLinksToTheStorefrontRoute(t *testing.T) {
	queries := newFakeQueries()
	mailer := &common.InMemoryEmail{}
	seedUser(t, queries, "linked@example.com")
	handler := newTestHandler(t, queries, mailer)

	rec := httptest.NewRecorder()
	handler.ResendVerification(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/email/resend", bytes.NewBufferString(`{"email":"linked@example.com"}`)))

	if len(mailer.Outbox) != 1 {
		t.Fatalf("expected one email, got %d", len(mailer.Outbox))
	}
	body := mailer.Outbox[0].HTML
	if !strings.Contains(body, "https://example.com/verify-email?token=") {
		t.Fatalf("verification link is not absolute or points at the wrong route: %q", body)
	}
}

func TestResetEmailLinksToTheStorefrontRoute(t *testing.T) {
	queries := newFakeQueries()
	mailer := &common.InMemoryEmail{}
	seedUser(t, queries, "reset-link@example.com")
	handler := newTestHandler(t, queries, mailer)

	rec := httptest.NewRecorder()
	handler.Forgot(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/password/forgot", bytes.NewBufferString(`{"email":"reset-link@example.com"}`)))

	if len(mailer.Outbox) != 1 {
		t.Fatalf("expected one email, got %d", len(mailer.Outbox))
	}
	body := mailer.Outbox[0].HTML
	// The storefront route is /reset-password; /reset is a 404.
	if !strings.Contains(body, "https://example.com/reset-password?token=") {
		t.Fatalf("reset link points at a route the storefront does not serve: %q", body)
	}
}

func TestLocaleOfTheProfile(t *testing.T) {
	queries := newFakeQueries()
	userID := seedUser(t, queries, "locale@example.com")
	handler := newTestHandler(t, queries, &common.InMemoryEmail{})
	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/me", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		handler.UpdateProfile(rec, req.WithContext(common.WithUserID(req.Context(), userID)))
		return rec
	}

	rec := patch(`{"locale":"en"}`)
	if rec.Code != http.StatusOK || decodeUserData(t, rec.Body.Bytes())["locale"] != "en" {
		t.Fatalf("locale not saved: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	inStore := func(body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(body))
		return req.WithContext(tenant.WithTenant(req.Context(), uuid.NewString()))
	}
	handler.Register(rec, inStore(`{"name":"Ana","email":"ana@example.com","password":"hunter2!!","locale":"en"}`))
	if rec.Code != http.StatusCreated || decodeUserData(t, rec.Body.Bytes())["locale"] != "en" {
		t.Fatalf("locale not registered: %d %s", rec.Code, rec.Body)
	}

	for _, locale := range []string{`"fr"`, `"EN"`, `""`} {
		register := httptest.NewRecorder()
		handler.Register(register, inStore(`{"name":"Budi","email":"budi@example.com","password":"hunter2!!","locale":`+locale+`}`))
		for _, rec := range []*httptest.ResponseRecorder{patch(`{"locale":` + locale + `}`), register} {
			var body struct {
				Error struct {
					Code    string            `json:"code"`
					Details map[string]string `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusBadRequest || body.Error.Code != "VALIDATION_ERROR" || body.Error.Details["field"] != "locale" {
				t.Fatalf("locale %s: %d %+v", locale, rec.Code, body)
			}
		}
	}
}
