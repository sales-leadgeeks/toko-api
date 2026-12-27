package loyalty

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
)

const (
	defaultTransactionLimit = 10
	maxTransactionLimit     = 100
)

var transactionTypes = []string{"earned", "redeemed", "expired", "adjusted", "bonus"}

type Handler struct {
	Svc *Service
}

func (h *Handler) GetProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := requestUser(w, r)
	if !ok {
		return
	}
	profile, err := h.Svc.GetProfile(r.Context(), userID)
	if errors.Is(err, pgx.ErrNoRows) {
		common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "loyalty profile not found", nil)
		return
	}
	if err != nil {
		writeError(w, r, err, "GET_FAILED", "failed to get loyalty profile")
		return
	}
	common.JSON(w, http.StatusOK, profile)
}

func (h *Handler) GetTransactions(w http.ResponseWriter, r *http.Request) {
	userID, ok := requestUser(w, r)
	if !ok {
		return
	}
	kind := strings.TrimSpace(r.URL.Query().Get("type"))
	if kind != "" && !slices.Contains(transactionTypes, kind) {
		common.JSONError(w, http.StatusBadRequest, "VALIDATION_ERROR", "unknown transaction type", map[string]any{"field": "type"})
		return
	}
	page, limit := common.ParsePagination(r, defaultTransactionLimit)
	limit = min(limit, maxTransactionLimit)
	page = min(page, 1_000_000)

	rows, total, err := h.Svc.GetTransactions(r.Context(), userID, kind, int32(page), int32(limit))
	if err != nil {
		writeError(w, r, err, "LIST_FAILED", "failed to list transactions")
		return
	}
	if rows == nil {
		rows = []Transaction{}
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"data": rows,
		"meta": map[string]any{
			"page":        page,
			"limit":       limit,
			"total":       total,
			"total_pages": max(1, (total+int64(limit)-1)/int64(limit)),
		},
	})
}

func (h *Handler) RedeemReward(w http.ResponseWriter, r *http.Request) {
	userID, ok := requestUser(w, r)
	if !ok {
		return
	}
	var req struct {
		RewardID string `json:"reward_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "INVALID_BODY", "invalid request body", nil)
		return
	}
	req.RewardID = strings.TrimSpace(req.RewardID)
	if req.RewardID == "" {
		common.JSONError(w, http.StatusBadRequest, "MISSING_REWARD", "reward_id is required", nil)
		return
	}
	redemption, err := h.Svc.Redeem(r.Context(), userID, req.RewardID, strings.TrimSpace(r.Header.Get("Idempotency-Key")))
	if err != nil {
		writeError(w, r, err, "REDEEM_FAILED", "failed to redeem reward")
		return
	}
	if redemption.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"success":          true,
		"message":          "Reward redeemed successfully",
		"remaining_points": redemption.Transaction.Balance,
		"transaction":      redemption.Transaction,
	})
}

func requestUser(w http.ResponseWriter, r *http.Request) (pgtype.UUID, bool) {
	raw, _ := common.UserID(r.Context())
	parsed, err := uuid.Parse(raw)
	if err != nil {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "login required", nil)
		return pgtype.UUID{}, false
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, true
}

// writeError answers an AppError as it is. Any other error is logged and answered
// with a general 500.
func writeError(w http.ResponseWriter, r *http.Request, err error, code, message string) {
	var appErr *common.AppError
	if errors.As(err, &appErr) {
		common.JSONError(w, appErr.HTTPStatus, appErr.Code, appErr.Message, appErr.Details)
		return
	}
	zerolog.Ctx(r.Context()).Error().Err(err).Msg(message)
	common.JSONError(w, http.StatusInternalServerError, code, message, nil)
}
