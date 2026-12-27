package experiments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

// Service reads and writes flags and experiments.
type Service struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
	// SubjectKey keys the hash an exposure is stored under. It does not take part in
	// the assignment, so changing it moves nobody.
	SubjectKey []byte
	// Consent tells whether a customer agreed to be counted in statistics.
	Consent func(ctx context.Context, user pgtype.UUID) (bool, error)
	// Enabled is EXPERIMENTS_ENABLED. Every flag is off without it.
	Enabled bool
}

// Assignments are the flags and experiments of one visitor.
type Assignments struct {
	Flags       map[string]bool       `json:"flags"`
	Experiments map[string]Assignment `json:"experiments"`
}

// Assignment is the variant a visitor gets.
type Assignment struct {
	Variant string `json:"variant"`
}

// FlagOn tells a handler whether a flag is on for a visitor. A flag that does not
// exist, or whose answer depends on a visitor nobody knows, is off.
func (s *Service) FlagOn(ctx context.Context, tenantID pgtype.UUID, key string, visitor Subject) (bool, error) {
	if !s.Enabled {
		return false, nil
	}
	flag, err := s.Q.GetFeatureFlag(ctx, dbgen.GetFeatureFlagParams{TenantID: tenantID, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load feature flag: %w", err)
	}
	on, _ := flagOn(tenantID, flag.Key, flag.Enabled, flag.RolloutBps, visitor)
	return on, nil
}

// Assign returns the flags and the variants of running experiments for a visitor.
// What cannot be decided without knowing the visitor is left out.
func (s *Service) Assign(ctx context.Context, tenantID pgtype.UUID, visitor Subject) (Assignments, error) {
	out := Assignments{Flags: map[string]bool{}, Experiments: map[string]Assignment{}}
	flags, err := s.Q.ListFeatureFlags(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("list feature flags: %w", err)
	}
	for _, flag := range flags {
		if on, known := flagOn(tenantID, flag.Key, flag.Enabled, flag.RolloutBps, visitor); known {
			out.Flags[flag.Key] = on
		}
	}
	running, err := s.Q.ListRunningExperiments(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("list running experiments: %w", err)
	}
	for _, experiment := range running {
		variants, err := parseVariants(experiment.Variants)
		if err != nil {
			return out, err
		}
		if variant := assign(tenantID, experiment.Key, variants, visitor); variant != "" {
			out.Experiments[experiment.Key] = Assignment{Variant: variant}
		}
	}
	return out, nil
}

// Expose records that a visitor saw a variant for the first time. It accepts only
// the variant the visitor is assigned, so nobody can count for another one. A
// customer who did not agree to statistics gets the variant but is not counted.
func (s *Service) Expose(ctx context.Context, tenantID pgtype.UUID, key, variant string, visitor Subject) error {
	stored, err := s.Q.GetRunningExperiment(ctx, dbgen.GetRunningExperimentParams{TenantID: tenantID, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		obs.IncExperimentExposure(obs.ExposureNotRunning)
		return common.ErrNotFound("no running experiment has this key")
	}
	if err != nil {
		return fmt.Errorf("load experiment: %w", err)
	}
	variants, err := parseVariants(stored)
	if err != nil {
		return err
	}
	if assign(tenantID, key, variants, visitor) != variant {
		obs.IncExperimentExposure(obs.ExposureWrongVariant)
		return common.NewAppError("VARIANT_MISMATCH", "this visitor has another variant, load the features again", http.StatusConflict, nil)
	}
	if visitor.customer.Valid {
		allowed, err := s.Consent(ctx, visitor.customer)
		if err != nil {
			return fmt.Errorf("read consent: %w", err)
		}
		if !allowed {
			obs.IncExperimentExposure(obs.ExposureNoConsent)
			return nil
		}
	}
	recorded, err := s.Q.RecordExposure(ctx, dbgen.RecordExposureParams{
		TenantID: tenantID, Key: key, Subject: s.hash(tenantID, visitor), Variant: variant, Variants: stored,
	})
	if err != nil {
		return fmt.Errorf("record exposure: %w", err)
	}
	result := obs.ExposureRecorded
	if recorded == 0 {
		result = obs.ExposureRepeated
	}
	obs.IncExperimentExposure(result)
	return nil
}

// hash is how an exposure names its visitor.
func (s *Service) hash(tenantID pgtype.UUID, visitor Subject) string {
	mac := hmac.New(sha256.New, s.SubjectKey)
	_, _ = mac.Write(append(tenantID.Bytes[:], visitor.id...))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func parseVariants(raw []byte) ([]Variant, error) {
	var variants []Variant
	if err := json.Unmarshal(raw, &variants); err != nil {
		return nil, fmt.Errorf("read variants: %w", err)
	}
	return variants, nil
}
