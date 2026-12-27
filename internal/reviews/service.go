// Package reviews implements product reviews, their statistics and helpful votes.
package reviews

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/media"
)

type Service struct {
	Q    *dbgen.Queries
	Pool *pgxpool.Pool
	// Media stores photos; nil means that a review cannot have any.
	Media *media.Service
}

// Scope addresses one product of one store.
type Scope struct {
	TenantID  pgtype.UUID
	ProductID pgtype.UUID
}

// Review is the API shape of a review (snake_case, see docs/contracts/reviews.md).
// A review without text has an empty comment.
type Review struct {
	ID           pgtype.UUID        `json:"id"`
	ProductID    pgtype.UUID        `json:"product_id"`
	UserID       pgtype.UUID        `json:"user_id"`
	TenantID     pgtype.UUID        `json:"tenant_id"`
	Rating       int32              `json:"rating"`
	Comment      string             `json:"comment"`
	Photos       []string           `json:"photos"`
	HelpfulCount int32              `json:"helpful_count"`
	MyVote       *string            `json:"my_vote"`
	CreatedAt    pgtype.Timestamptz `json:"created_at"`
	UpdatedAt    pgtype.Timestamptz `json:"updated_at"`
}

func reviewFrom(row dbgen.ListProductReviewsRow) Review {
	return Review{
		ID: row.ID, ProductID: row.ProductID, UserID: row.UserID, TenantID: row.TenantID, Rating: row.Rating,
		Comment: row.Comment.String, Photos: row.Photos, HelpfulCount: row.HelpfulCount, MyVote: common.VoteValue(row.Voted),
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func errExists() error {
	return common.NewAppError("REVIEW_EXISTS", "you have already reviewed this product", http.StatusConflict, nil)
}

// CanReview is asked before photos are read. The constraint decides when two reviews are
// sent at once.
func (s *Service) CanReview(ctx context.Context, in Scope, userID pgtype.UUID) error {
	found, err := s.Q.HasReviewed(ctx, dbgen.HasReviewedParams{ProductID: in.ProductID, UserID: userID, TenantID: in.TenantID})
	if err != nil {
		return fmt.Errorf("look for a review: %w", err)
	}
	if found {
		return errExists()
	}
	return nil
}

// Create stores the customer's one review of the product. files are photos as
// they were uploaded.
func (s *Service) Create(ctx context.Context, in Scope, userID pgtype.UUID, rating int32, comment string, files [][]byte) (Review, error) {
	photos, urls := make([]media.Stored, 0, len(files)), make([]string, 0, len(files))
	for _, file := range files {
		photo, err := s.Media.Upload(ctx, "reviews", file)
		if err != nil {
			return Review{}, err
		}
		photos, urls = append(photos, photo), append(urls, photo.URL)
	}
	var row dbgen.Review
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) (err error) {
		q := s.Q.WithTx(tx)
		row, err = q.CreateReview(ctx, dbgen.CreateReviewParams{
			ProductID: in.ProductID, UserID: userID, Rating: rating, TenantID: in.TenantID,
			Comment: pgtype.Text{String: comment, Valid: comment != ""},
		})
		if err != nil || len(photos) == 0 {
			return err
		}
		for i, photo := range photos {
			if err := q.AddReviewPhoto(ctx, dbgen.AddReviewPhotoParams{
				ReviewID: row.ID, Position: int32(i), Url: photo.URL, Width: photo.Width, Height: photo.Height,
				Variants: photo.Variants, StorageFiles: photo.Files,
			}); err != nil {
				return err
			}
		}
		return media.Keep(ctx, q, photos...)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Review{}, errExists()
	}
	if err != nil {
		return Review{}, fmt.Errorf("create review: %w", err)
	}
	return reviewFrom(dbgen.ListProductReviewsRow{
		ID: row.ID, ProductID: row.ProductID, UserID: row.UserID, TenantID: row.TenantID, Rating: row.Rating,
		Comment: row.Comment, Photos: urls, HelpfulCount: row.HelpfulCount, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}), nil
}

// List returns one page. viewerID fills in MyVote and may be invalid for guests.
func (s *Service) List(ctx context.Context, in Scope, viewerID pgtype.UUID, sort string, page, limit int) ([]Review, error) {
	rows, err := s.Q.ListProductReviews(ctx, dbgen.ListProductReviewsParams{
		ViewerID: viewerID, ProductID: in.ProductID, TenantID: in.TenantID, Sort: sort,
		LimitValue: int32(limit), OffsetValue: int32((page - 1) * limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list reviews: %w", err)
	}
	out := make([]Review, 0, len(rows))
	for _, row := range rows {
		out = append(out, reviewFrom(row))
	}
	return out, nil
}

func (s *Service) Stats(ctx context.Context, in Scope) (dbgen.GetReviewStatsRow, error) {
	return s.Q.GetReviewStats(ctx, dbgen.GetReviewStatsParams{ProductID: in.ProductID, TenantID: in.TenantID})
}

// Delete removes the customer's own review of the product.
func (s *Service) Delete(ctx context.Context, in Scope, userID pgtype.UUID) error {
	n, err := s.Q.DeleteReviewByUser(ctx, dbgen.DeleteReviewByUserParams{ProductID: in.ProductID, UserID: userID, TenantID: in.TenantID})
	if err != nil {
		return fmt.Errorf("delete review: %w", err)
	}
	if n == 0 {
		return common.ErrNotFound("review not found")
	}
	return nil
}

// Vote sets (up) or clears the user's vote on another customer's review and
// returns the new count. The review row is locked so that votes at the same
// moment are all counted.
func (s *Service) Vote(ctx context.Context, tenantID, reviewID, userID pgtype.UUID, up bool) (int32, error) {
	var count int32
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := s.Q.WithTx(tx)
		author, err := q.LockReview(ctx, dbgen.LockReviewParams{ID: reviewID, TenantID: tenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			return common.ErrNotFound("review not found")
		}
		if err != nil {
			return err
		}
		if author == userID {
			return common.NewAppError("OWN_REVIEW", "you cannot vote on your own review", http.StatusForbidden, nil)
		}
		if up {
			err = q.VoteReview(ctx, dbgen.VoteReviewParams{ReviewID: reviewID, UserID: userID})
		} else {
			err = q.UnvoteReview(ctx, dbgen.UnvoteReviewParams{ReviewID: reviewID, UserID: userID})
		}
		if err != nil {
			return err
		}
		count, err = q.RecountReviewVotes(ctx, reviewID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("vote on review: %w", err)
	}
	return count, nil
}
