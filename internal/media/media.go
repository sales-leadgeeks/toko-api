// Package media stores uploaded images: it checks them, makes the smaller copies
// and keeps them in an S3-compatible bucket.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// uploadGrace is how long an upload may take before its objects count as left
// behind.
const uploadGrace = time.Hour

// Variant is one stored copy of an image.
type Variant struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Image is the API shape of an image. An image that lives elsewhere has only a URL.
type Image struct {
	ID       string             `json:"id"`
	URL      string             `json:"url"`
	AltText  string             `json:"altText"`
	Position int                `json:"position"`
	Width    int                `json:"width,omitempty"`
	Height   int                `json:"height,omitempty"`
	Variants map[string]Variant `json:"variants"`
}

// FromRow builds the API shape from the columns of an image row.
func FromRow(id pgtype.UUID, url, altText string, position int, width, height pgtype.Int4, variants []byte) Image {
	image := Image{
		ID: id.String(), URL: url, AltText: altText, Position: position,
		Width: int(width.Int32), Height: int(height.Int32), Variants: map[string]Variant{},
	}
	_ = json.Unmarshal(variants, &image.Variants) // written by this package
	return image
}

// Stored is an uploaded image whose row is not saved yet.
type Stored struct {
	URL           string
	Width, Height int32
	Variants      []byte   // JSON of map[string]Variant
	Files         []string // object keys
}

// Service stores images. A nil Service means that uploads are switched off.
type Service struct {
	Pool    *pgxpool.Pool
	Q       *dbgen.Queries
	Storage Storage
}

// Upload checks a file and stores its copies under folder. The caller saves the
// row and calls Keep in the same transaction; without that the copies are deleted
// later.
func (s *Service) Upload(ctx context.Context, folder string, file []byte) (Stored, error) {
	if s == nil {
		return Stored{}, unavailable(nil)
	}
	picture, err := render(ctx, file)
	if err != nil {
		return Stored{}, refusal(err)
	}
	base := folder + "/" + uuid.NewString() + "/"
	largest := picture.renditions[0]
	stored := Stored{Width: int32(largest.width), Height: int32(largest.height)}
	variants := map[string]Variant{}
	for _, r := range picture.renditions {
		key := base + r.name + "." + picture.extension
		stored.Files = append(stored.Files, key)
		variants[r.name] = Variant{URL: s.Storage.URL(key), Width: r.width, Height: r.height}
	}
	stored.URL = variants[largest.name].URL
	if stored.Variants, err = json.Marshal(variants); err != nil {
		return Stored{}, err
	}
	due := pgtype.Timestamptz{Time: time.Now().Add(uploadGrace), Valid: true}
	if err := s.Q.ReserveMediaObjects(ctx, dbgen.ReserveMediaObjectsParams{ObjectKeys: stored.Files, DeleteAfter: due}); err != nil {
		return Stored{}, fmt.Errorf("reserve media: %w", err)
	}
	for i, r := range picture.renditions {
		if err := s.Storage.Put(ctx, stored.Files[i], picture.contentType, r.body); err != nil {
			zerolog.Ctx(ctx).Error().Err(err).Msg("media: upload failed")
			return Stored{}, unavailable(err)
		}
	}
	return stored, nil
}

// Keep takes the files of saved rows off the list of files to delete.
func Keep(ctx context.Context, q *dbgen.Queries, stored ...Stored) error {
	var files []string
	for _, s := range stored {
		files = append(files, s.Files...)
	}
	kept, err := q.KeepMediaObjects(ctx, files)
	if err != nil {
		return fmt.Errorf("keep media: %w", err)
	}
	if kept != int64(len(files)) {
		return errors.New("keep media: the files were deleted before the row was saved")
	}
	return nil
}

// DeleteLeftovers deletes the files of deleted rows and of interrupted uploads.
func (s *Service) DeleteLeftovers(ctx context.Context) (deleted int, err error) {
	const batch = 50
	for {
		var done, removed int
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			q := s.Q.WithTx(tx)
			keys, err := q.ListDueMediaDeletions(ctx, batch)
			if err != nil || len(keys) == 0 {
				return err
			}
			urls := make([]string, len(keys))
			for i, key := range keys {
				urls[i] = s.Storage.URL(key)
			}
			// Releases before the media library save the pictures of a product by deleting
			// and adding all of them, which lists files that are still shown.
			used, err := q.ListUsedMediaURLs(ctx, urls)
			if err != nil {
				return err
			}
			for i, key := range keys {
				if slices.Contains(used, urls[i]) {
					continue
				}
				if err := s.Storage.Delete(ctx, key); err != nil {
					return err // the whole batch comes again; deleting twice does no harm
				}
				removed++
			}
			_, err = q.KeepMediaObjects(ctx, keys)
			done = len(keys)
			return err
		})
		if err != nil {
			return deleted, fmt.Errorf("delete media: %w", err)
		}
		deleted += removed
		if done < batch {
			return deleted, nil
		}
	}
}

// Check refuses what Upload refuses by the head of a file. Of several files, check all
// before the first upload: that one is work, and is not taken back at once.
func (s *Service) Check(file []byte) error {
	if s == nil {
		return unavailable(nil)
	}
	_, err := check(file)
	return refusal(err)
}

func refusal(err error) error {
	switch {
	case errors.Is(err, errUnsupported):
		return common.NewAppError("UNSUPPORTED_MEDIA_TYPE", "the file must be a JPEG, PNG, WebP or GIF image", http.StatusUnsupportedMediaType, nil)
	case errors.Is(err, errTooLarge):
		return common.ErrValidation("file", fmt.Sprintf("the image must have at most %d pixels per side", MaxSide))
	}
	return err
}

func unavailable(err error) error {
	return &common.AppError{HTTPStatus: http.StatusServiceUnavailable, Code: "STORAGE_UNAVAILABLE", Message: "images cannot be stored right now; remove them and send it again", Err: err}
}
