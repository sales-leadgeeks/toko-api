// Package qa implements product questions, their answers and helpful votes. A
// question is always addressed through its store and product.
package qa

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

type Service struct {
	Q    *dbgen.Queries
	Pool *pgxpool.Pool
}

// Scope addresses one product of one store.
type Scope struct {
	TenantID  pgtype.UUID
	ProductID pgtype.UUID
}

// Question is the API shape of a question (snake_case, see docs/contracts/qa.md).
type Question struct {
	ID           pgtype.UUID        `json:"id"`
	ProductID    pgtype.UUID        `json:"product_id"`
	UserID       pgtype.UUID        `json:"user_id"`
	TenantID     pgtype.UUID        `json:"tenant_id"`
	Question     string             `json:"question"`
	Answer       pgtype.Text        `json:"answer"`
	AnsweredBy   pgtype.UUID        `json:"answered_by"`
	AnsweredAt   pgtype.Timestamptz `json:"answered_at"`
	Status       string             `json:"status"`
	HelpfulCount int32              `json:"helpful_count"`
	MyVote       *string            `json:"my_vote"`
	CreatedAt    pgtype.Timestamptz `json:"created_at"`
	UpdatedAt    pgtype.Timestamptz `json:"updated_at"`
}

func questionFrom(row dbgen.ListProductQuestionsRow) Question {
	q := Question{
		ID: row.ID, ProductID: row.ProductID, UserID: row.UserID, TenantID: row.TenantID, Question: row.Question,
		Answer: row.Answer, AnsweredBy: row.AnsweredBy, AnsweredAt: row.AnsweredAt, Status: "pending",
		HelpfulCount: row.HelpfulCount, MyVote: common.VoteValue(row.Voted), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.Answer.Valid {
		q.Status = "answered"
	}
	return q
}

func (s *Service) Create(ctx context.Context, in Scope, userID pgtype.UUID, text string) (Question, error) {
	row, err := s.Q.CreateQuestion(ctx, dbgen.CreateQuestionParams{ProductID: in.ProductID, UserID: userID, Question: text, TenantID: in.TenantID})
	if err != nil {
		return Question{}, fmt.Errorf("create question: %w", err)
	}
	return questionFrom(dbgen.ListProductQuestionsRow{
		ID: row.ID, ProductID: row.ProductID, UserID: row.UserID, TenantID: row.TenantID, Question: row.Question,
		HelpfulCount: row.HelpfulCount, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}), nil
}

// List returns one page and the number of questions of the product. viewerID
// fills in MyVote and may be invalid for guests.
func (s *Service) List(ctx context.Context, in Scope, viewerID pgtype.UUID, sort string, page, limit int) ([]Question, int64, error) {
	total, err := s.Q.CountProductQuestions(ctx, dbgen.CountProductQuestionsParams{ProductID: in.ProductID, TenantID: in.TenantID})
	if err != nil {
		return nil, 0, fmt.Errorf("count questions: %w", err)
	}
	rows, err := s.Q.ListProductQuestions(ctx, dbgen.ListProductQuestionsParams{
		ViewerID: viewerID, ProductID: in.ProductID, TenantID: in.TenantID, Sort: sort,
		LimitValue: int32(limit), OffsetValue: int32((page - 1) * limit),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list questions: %w", err)
	}
	out := make([]Question, 0, len(rows))
	for _, row := range rows {
		out = append(out, questionFrom(row))
	}
	return out, total, nil
}

func (s *Service) Answer(ctx context.Context, in Scope, questionID, staffID pgtype.UUID, text string) (Question, error) {
	row, err := s.Q.AnswerQuestion(ctx, dbgen.AnswerQuestionParams{
		Answer: text, AnsweredBy: staffID, ID: questionID, ProductID: in.ProductID, TenantID: in.TenantID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Question{}, common.ErrNotFound("question not found")
	}
	if err != nil {
		return Question{}, fmt.Errorf("answer question: %w", err)
	}
	return questionFrom(dbgen.ListProductQuestionsRow(row)), nil
}

// Vote sets (up) or clears the user's vote and returns the new count. Repeating a
// vote changes nothing. The question row is locked so that votes at the same
// moment are all counted.
func (s *Service) Vote(ctx context.Context, in Scope, questionID, userID pgtype.UUID, up bool) (int32, error) {
	var count int32
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := s.Q.WithTx(tx)
		if _, err := q.LockQuestion(ctx, dbgen.LockQuestionParams{ID: questionID, ProductID: in.ProductID, TenantID: in.TenantID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return common.ErrNotFound("question not found")
			}
			return err
		}
		var err error
		if up {
			err = q.VoteQuestion(ctx, dbgen.VoteQuestionParams{QuestionID: questionID, UserID: userID})
		} else {
			err = q.UnvoteQuestion(ctx, dbgen.UnvoteQuestionParams{QuestionID: questionID, UserID: userID})
		}
		if err != nil {
			return err
		}
		count, err = q.RecountQuestionVotes(ctx, questionID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("vote on question: %w", err)
	}
	return count, nil
}
