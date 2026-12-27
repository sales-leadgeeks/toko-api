package experiments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

const (
	statusDraft   = "draft"
	statusRunning = "running"
	statusStopped = "stopped"

	maxKeyLen         = 64
	maxDescriptionLen = 500
	minVariants       = 2
	maxVariants       = 10
	maxWeight         = 10_000
)

// Flag is a feature flag as staff see it.
type Flag struct {
	Key         string    `json:"key"`
	Enabled     bool      `json:"enabled"`
	RolloutBps  int32     `json:"rolloutBps"`
	Description string    `json:"description"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// Experiment is an experiment as staff see it.
type Experiment struct {
	Key         string           `json:"key"`
	Status      string           `json:"status"`
	Description string           `json:"description"`
	Variants    []CountedVariant `json:"variants"`
	CreatedAt   time.Time        `json:"createdAt"`
	UpdatedAt   time.Time        `json:"updatedAt"`
}

// CountedVariant is a variant with the number of visitors who saw it.
type CountedVariant struct {
	Variant
	Exposures int64 `json:"exposures"`
}

// ListFlags returns the flags of a store.
func (s *Service) ListFlags(ctx context.Context, tenantID pgtype.UUID) ([]Flag, error) {
	rows, err := s.Q.ListFeatureFlags(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list feature flags: %w", err)
	}
	out := make([]Flag, 0, len(rows))
	for _, row := range rows {
		out = append(out, flagFrom(row))
	}
	return out, nil
}

// SaveFlag creates or replaces a flag.
func (s *Service) SaveFlag(ctx context.Context, tenantID pgtype.UUID, flag Flag) (Flag, error) {
	if err := validateText(flag.Key, flag.Description); err != nil {
		return Flag{}, err
	}
	if flag.RolloutBps < 0 || flag.RolloutBps > fullRollout {
		return Flag{}, common.ErrValidation("rolloutBps", "rolloutBps must be between 0 and 10000")
	}
	row, err := s.Q.SaveFeatureFlag(ctx, dbgen.SaveFeatureFlagParams{
		TenantID: tenantID, Key: flag.Key, Enabled: flag.Enabled, RolloutBps: flag.RolloutBps, Description: flag.Description,
	})
	if err != nil {
		return Flag{}, fmt.Errorf("save feature flag: %w", err)
	}
	return flagFrom(row), nil
}

// ListExperiments returns the experiments of a store with their exposures.
func (s *Service) ListExperiments(ctx context.Context, tenantID pgtype.UUID) ([]Experiment, error) {
	rows, err := s.Q.ListExperiments(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list experiments: %w", err)
	}
	return s.withExposures(ctx, tenantID, pgtype.Text{}, rows...)
}

// SaveExperiment creates or replaces an experiment. Its variants are fixed while it
// runs and once a visitor was counted: other weights would move visitors to another
// variant, and the counts would mix two experiments.
func (s *Service) SaveExperiment(ctx context.Context, tenantID pgtype.UUID, key, status, description string, variants []Variant) (Experiment, error) {
	if err := validateText(key, description); err != nil {
		return Experiment{}, err
	}
	if !slices.Contains([]string{statusDraft, statusRunning, statusStopped}, status) {
		return Experiment{}, common.ErrValidation("status", "status must be draft, running or stopped")
	}
	if err := validateVariants(variants); err != nil {
		return Experiment{}, err
	}
	raw, err := json.Marshal(variants)
	if err != nil {
		return Experiment{}, fmt.Errorf("write variants: %w", err)
	}
	var saved dbgen.Experiment
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := s.Q.WithTx(tx)
		var err error
		saved, err = q.CreateExperiment(ctx, dbgen.CreateExperimentParams{TenantID: tenantID, Key: key, Status: status, Description: description, Variants: raw})
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		current, err := q.LockExperiment(ctx, dbgen.LockExperimentParams{TenantID: tenantID, Key: key})
		if err != nil {
			return err
		}
		if err := variantsMayChange(ctx, q, current, variants); err != nil {
			return err
		}
		saved, err = q.UpdateExperiment(ctx, dbgen.UpdateExperimentParams{TenantID: tenantID, Key: key, Status: status, Description: description, Variants: raw})
		return err
	})
	if err != nil {
		return Experiment{}, fmt.Errorf("save experiment: %w", err)
	}
	out, err := s.withExposures(ctx, tenantID, pgtype.Text{String: key, Valid: true}, saved)
	if err != nil {
		return Experiment{}, err
	}
	return out[0], nil
}

// variantsMayChange refuses other variants once visitors may have seen one. The
// caller holds the lock of the experiment, so no exposure is recorded meanwhile.
func variantsMayChange(ctx context.Context, q *dbgen.Queries, current dbgen.Experiment, wanted []Variant) error {
	variants, err := parseVariants(current.Variants)
	if err != nil {
		return err
	}
	if slices.Equal(variants, wanted) {
		return nil
	}
	exposures, err := q.CountExposures(ctx, dbgen.CountExposuresParams{TenantID: current.TenantID, ExperimentKey: pgtype.Text{String: current.Key, Valid: true}})
	if err != nil {
		return err
	}
	if current.Status == statusRunning || len(exposures) > 0 {
		return common.NewAppError("EXPERIMENT_LOCKED",
			"the variants cannot change while the experiment is running or after visitors were counted; create one with another key", http.StatusConflict, nil)
	}
	return nil
}

func (s *Service) withExposures(ctx context.Context, tenantID pgtype.UUID, key pgtype.Text, rows ...dbgen.Experiment) ([]Experiment, error) {
	counts, err := s.Q.CountExposures(ctx, dbgen.CountExposuresParams{TenantID: tenantID, ExperimentKey: key})
	if err != nil {
		return nil, fmt.Errorf("count exposures: %w", err)
	}
	exposures := map[[2]string]int64{}
	for _, count := range counts {
		exposures[[2]string{count.ExperimentKey, count.Variant}] = count.Subjects
	}
	out := make([]Experiment, 0, len(rows))
	for _, row := range rows {
		variants, err := parseVariants(row.Variants)
		if err != nil {
			return nil, err
		}
		counted := make([]CountedVariant, 0, len(variants))
		for _, v := range variants {
			counted = append(counted, CountedVariant{Variant: v, Exposures: exposures[[2]string{row.Key, v.Key}]})
		}
		out = append(out, Experiment{
			Key: row.Key, Status: row.Status, Description: row.Description, Variants: counted,
			CreatedAt: row.CreatedAt.Time.UTC(), UpdatedAt: row.UpdatedAt.Time.UTC(),
		})
	}
	return out, nil
}

func flagFrom(row dbgen.FeatureFlag) Flag {
	return Flag{Key: row.Key, Enabled: row.Enabled, RolloutBps: row.RolloutBps, Description: row.Description, UpdatedAt: row.UpdatedAt.Time.UTC()}
}

var keyPattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

func validKey(key string) bool { return len(key) <= maxKeyLen && keyPattern.MatchString(key) }

func validateText(key, description string) error {
	if !validKey(key) {
		return common.ErrValidation("key", "a key has at most 64 lower-case letters and digits, separated by - _ or .")
	}
	if utf8.RuneCountInString(description) > maxDescriptionLen {
		return common.ErrValidation("description", "description must have at most 500 characters")
	}
	return nil
}

func validateVariants(variants []Variant) error {
	if len(variants) < minVariants || len(variants) > maxVariants {
		return common.ErrValidation("variants", "an experiment has 2 to 10 variants")
	}
	seen := map[string]bool{}
	for i, v := range variants {
		field := fmt.Sprintf("variants.%d.", i)
		switch {
		case !validKey(v.Key):
			return common.ErrValidation(field+"key", "a key has at most 64 lower-case letters and digits, separated by - _ or .")
		case seen[v.Key]:
			return common.ErrValidation(field+"key", "each variant needs its own key")
		case v.Weight < 1 || v.Weight > maxWeight:
			return common.ErrValidation(field+"weight", "weight must be between 1 and 10000")
		}
		seen[v.Key] = true
	}
	return nil
}
