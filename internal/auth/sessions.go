package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	db "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

// refreshGrace is how long a refresh token still answers after it was exchanged.
// Two tabs, or a request that is sent again, use the same token at almost the
// same moment.
const refreshGrace = 30 * time.Second

// ListSessions returns the user's live sessions, the last used one first.
// currentToken is the caller's refresh token, if known; its session is marked.
func (s *Service) ListSessions(ctx context.Context, userID, currentToken string) ([]SessionInfo, error) {
	id, err := pgUUIDFromString(userID)
	if err != nil {
		return nil, common.NewAppError("UNAUTHORIZED", "unauthorized", httpStatusUnauthorized, nil)
	}
	sessions, err := s.queries.ListSessions(ctx, db.ListSessionsParams{UserID: id, Now: pgTimestamp(s.now())})
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	current := hashRefreshToken(currentToken)
	result := make([]SessionInfo, 0, len(sessions))
	for _, sess := range sessions {
		active := sess.CreatedAt.Time
		if sess.LastUsedAt.Valid {
			active = sess.LastUsedAt.Time
		}
		result = append(result, SessionInfo{
			ID:         uuidString(sess.ID),
			Device:     sess.UserAgent.String,
			IPAddress:  sess.Ip.String,
			LastActive: active,
			Current:    currentToken != "" && sess.RefreshToken == current,
		})
	}
	return result, nil
}

// Refresh exchanges a refresh token for a new one and a new access token. A
// refresh token is exchanged once. Within refreshGrace the old token gives the
// same next token again, for a second tab or an answer that got lost; if the
// session has moved on since, only an access token (RefreshToken is empty). After
// that, an old token means that it was copied: the session ends for everybody who
// holds one of its tokens.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (RefreshResult, error) {
	token := strings.TrimSpace(refreshToken)
	if token == "" {
		return RefreshResult{}, errInvalidRefreshToken()
	}
	now := s.now()
	result := RefreshResult{RefreshToken: s.nextRefreshToken(token), RefreshExpiry: now.Add(s.refreshTTL)}
	session, err := s.queries.RotateSessionToken(ctx, db.RotateSessionTokenParams{
		NewToken: hashRefreshToken(result.RefreshToken), NewExpiresAt: pgTimestamp(result.RefreshExpiry),
		Now: pgTimestamp(now), OldToken: hashRefreshToken(token),
	})
	user := session.SessionUser
	if errors.Is(err, pgx.ErrNoRows) {
		var used db.GetUsedSessionTokenRow
		used, err = s.usedRefreshToken(ctx, token, now)
		user, result.RefreshExpiry = used.UserID, used.ExpiresAt.Time
		if used.RefreshToken != hashRefreshToken(result.RefreshToken) {
			result.RefreshToken, result.RefreshExpiry = "", time.Time{}
		}
	}
	if err != nil {
		return RefreshResult{}, fmt.Errorf("refresh session: %w", err)
	}
	result.AccessToken, result.AccessExpiry, err = s.signAccessToken(uuidString(user))
	if err != nil {
		return RefreshResult{}, fmt.Errorf("sign access token: %w", err)
	}
	return result, nil
}

// nextRefreshToken derives the token that follows another one. Only this server
// can compute it, and it can compute it again when the same token comes twice.
func (s *Service) nextRefreshToken(token string) string {
	mac := hmac.New(sha512.New, s.secret)
	_, _ = mac.Write([]byte("refresh token after " + token))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// usedRefreshToken handles a token no session has any more. It returns the
// session of a token that was exchanged a moment ago.
func (s *Service) usedRefreshToken(ctx context.Context, token string, now time.Time) (db.GetUsedSessionTokenRow, error) {
	used, err := s.queries.GetUsedSessionToken(ctx, db.GetUsedSessionTokenParams{TokenHash: hashRefreshToken(token), Now: pgTimestamp(now)})
	if errors.Is(err, pgx.ErrNoRows) {
		return used, errInvalidRefreshToken()
	}
	if err != nil || now.Sub(used.UsedAt.Time) <= refreshGrace {
		return used, err
	}
	if err := s.queries.DeleteSession(ctx, used.SessionID); err != nil {
		return used, err
	}
	obs.IncRefreshTokenReuse()
	zerolog.Ctx(ctx).Warn().Str("user_id", uuidString(used.UserID)).Str("session_id", uuidString(used.SessionID)).
		Msg("auth: an exchanged refresh token was used again; session ended")
	return used, errInvalidRefreshToken()
}

func errInvalidRefreshToken() error {
	return common.NewAppError("UNAUTHORIZED", "invalid refresh token", httpStatusUnauthorized, nil)
}
