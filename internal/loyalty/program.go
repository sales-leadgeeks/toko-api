package loyalty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Upper limits of what staff can save. They keep every calculation far from an
// overflow and catch a slip such as a price typed into the points field.
const (
	maxPointsPerAmount = 1_000
	maxMoney           = 1_000_000_000
	maxTierPoints      = 1_000_000_000
	maxRewardPoints    = 1_000_000
	maxReferralLimit   = 1_000
	maxHoldDays        = 90
	bpsUnit            = 10_000
)

// tierNames are the tiers, lowest first. The table and the storefront know no
// other names.
var tierNames = []string{"bronze", "silver", "gold", "platinum"}

// Program is how a store gives points.
type Program struct {
	Enabled  bool     `json:"-"`
	Earning  Earning  `json:"earning"`
	Tiers    []Tier   `json:"tiers"`
	Referral Referral `json:"referral"`
	// EnabledAt is when the program was last switched on. The database sets it.
	EnabledAt time.Time `json:"enabledAt,omitzero"`
}

// Earning gives PointsPerAmount for every full Amount paid for goods.
type Earning struct {
	PointsPerAmount int64 `json:"pointsPerAmount"`
	Amount          int64 `json:"amount"`
}

// Tier multiplies the points of a customer with at least MinLifetimePoints.
type Tier struct {
	Name              string `json:"name"`
	MinLifetimePoints int64  `json:"minLifetimePoints"`
	MultiplierBps     int64  `json:"multiplierBps"`
}

// Referral rewards a customer for a new customer.
type Referral struct {
	Enabled bool `json:"enabled"`
	// RewardPoints goes to the referrer.
	RewardPoints int64 `json:"rewardPoints"`
	// MinOrderAmount is what the new customer has to spend on goods in one order.
	MinOrderAmount int64 `json:"minOrderAmount"`
	// HoldDays is how long after its delivery that order must stay without refund.
	HoldDays int64 `json:"holdDays"`
	// Limit is how many rewards one customer can get.
	Limit int64 `json:"limit"`
}

// defaultProgram is what a store without a saved program shows. The tiers are the
// ones the storefront has always shown.
func defaultProgram() Program {
	return Program{
		Earning: Earning{PointsPerAmount: 1, Amount: 1_000},
		Tiers: []Tier{
			{"bronze", 0, 10_000},
			{"silver", 1_000, 12_500},
			{"gold", 5_000, 15_000},
			{"platinum", 20_000, 20_000},
		},
		Referral: Referral{RewardPoints: 250, MinOrderAmount: 50_000, HoldDays: 14, Limit: 20},
	}
}

func (p Program) validate() error {
	between := func(field string, value, low, high int64) error {
		if value < low || value > high {
			return common.ErrValidation(field, fmt.Sprintf("%s must be between %d and %d", field, low, high))
		}
		return nil
	}
	err := errors.Join(
		between("earning.pointsPerAmount", p.Earning.PointsPerAmount, 1, maxPointsPerAmount),
		between("earning.amount", p.Earning.Amount, 1, maxMoney),
		between("referral.rewardPoints", p.Referral.RewardPoints, 1, maxRewardPoints),
		between("referral.minOrderAmount", p.Referral.MinOrderAmount, 1, maxMoney),
		between("referral.holdDays", p.Referral.HoldDays, 1, maxHoldDays),
		between("referral.limit", p.Referral.Limit, 1, maxReferralLimit),
	)
	if err != nil {
		return err
	}
	if len(p.Tiers) == 0 || len(p.Tiers) > len(tierNames) {
		return common.ErrValidation("tiers", "tiers must have 1 to 4 entries")
	}
	rank := -1
	for i, tier := range p.Tiers {
		field := fmt.Sprintf("tiers.%d.", i)
		// Ascending ranks also mean that no name is used twice.
		next := slices.Index(tierNames, tier.Name)
		if next <= rank {
			return common.ErrValidation(field+"name", "tier names must be bronze, silver, gold or platinum, each once and in this order")
		}
		rank = next
		low, high := int64(0), int64(0)
		if i > 0 {
			low, high = p.Tiers[i-1].MinLifetimePoints+1, maxTierPoints
		}
		if tier.MinLifetimePoints < low || tier.MinLifetimePoints > high {
			return common.ErrValidation(field+"minLifetimePoints", "the first tier must start at 0 and every other one above the tier before it, at most at 1000000000")
		}
		if err := between(field+"multiplierBps", tier.MultiplierBps, bpsUnit, 10*bpsUnit); err != nil {
			return err
		}
	}
	return nil
}

// tier returns the index of the tier reached with these lifetime points.
func (p Program) tier(lifetime int32) int {
	reached := 0
	for i, tier := range p.Tiers {
		if int64(lifetime) >= tier.MinLifetimePoints {
			reached = i
		}
	}
	return reached
}

// points is what goods worth this much earn a customer who had these lifetime
// points before the order. Everything is rounded down. A result too large for the
// balance is cut to the largest one.
func (p Program) points(goods int64, lifetime int32) int32 {
	units := min(goods/p.Earning.Amount, math.MaxInt32)
	base := min(units*p.Earning.PointsPerAmount, math.MaxInt32)
	return int32(min(base*p.Tiers[p.tier(lifetime)].MultiplierBps/bpsUnit, math.MaxInt32))
}

// standing is the tier part of a profile. The next tier is empty in the highest one.
type standing struct {
	tier          string
	progress      int32 // percent of the way to the next tier
	nextThreshold int32
	nextTier      string
}

func (p Program) standing(lifetime int32) standing {
	i := p.tier(lifetime)
	if i == len(p.Tiers)-1 {
		return standing{tier: p.Tiers[i].Name, progress: 100}
	}
	from, to := p.Tiers[i].MinLifetimePoints, p.Tiers[i+1].MinLifetimePoints
	return standing{
		tier:          p.Tiers[i].Name,
		progress:      int32(max(int64(lifetime)-from, 0) * 100 / (to - from)),
		nextThreshold: int32(to),
		nextTier:      p.Tiers[i+1].Name,
	}
}

// errUnreadable is a saved program that no longer passes the checks.
var errUnreadable = errors.New("saved loyalty program is not valid")

// parseProgram reads a saved program. The checks run again: a rule edited by hand
// must not divide by zero.
func parseProgram(enabled bool, config []byte, updatedAt pgtype.Timestamptz) (Program, error) {
	p := defaultProgram()
	p.Tiers = nil
	if err := json.Unmarshal(config, &p); err != nil {
		return Program{}, fmt.Errorf("%w: %v", errUnreadable, err)
	}
	if err := p.validate(); err != nil {
		// Not wrapped: this is no mistake of whoever reads the program.
		return Program{}, fmt.Errorf("%w: %v", errUnreadable, err)
	}
	p.Enabled = enabled
	if p.EnabledAt.IsZero() {
		// Without a start every order ever delivered would earn points.
		p.EnabledAt = updatedAt.Time
	}
	return p, nil
}

// program returns the rules of a store and when they were saved. A store that
// saved none has the default ones, switched off.
func (s *Service) program(ctx context.Context, tenantID pgtype.UUID) (Program, pgtype.Timestamptz, error) {
	row, err := s.Q.GetLoyaltyProgram(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultProgram(), pgtype.Timestamptz{}, nil
	}
	if err != nil {
		return Program{}, pgtype.Timestamptz{}, fmt.Errorf("load loyalty program: %w", err)
	}
	p, err := parseProgram(row.Enabled, row.Config, row.UpdatedAt)
	if err == nil && p.Enabled {
		p.Enabled, err = s.mayRunProgram(ctx, tenantID)
	}
	return p, row.UpdatedAt, err
}

// mayRunProgram reports whether the operator lets a store give points.
func (s *Service) mayRunProgram(ctx context.Context, tenantID pgtype.UUID) (bool, error) {
	if len(s.Stores) > 0 {
		return slices.Contains(s.Stores, tenantID.Bytes), nil
	}
	allowed, err := s.Q.IsDefaultStore(ctx, tenantID)
	if err != nil {
		return false, fmt.Errorf("look up the default store: %w", err)
	}
	return allowed, nil
}

func (s *Service) saveProgram(ctx context.Context, tenantID pgtype.UUID, p Program) (Program, pgtype.Timestamptz, error) {
	p.EnabledAt = time.Time{} // the database decides
	config, err := json.Marshal(p)
	if err != nil {
		return Program{}, pgtype.Timestamptz{}, err
	}
	row, err := s.Q.SaveLoyaltyProgram(ctx, dbgen.SaveLoyaltyProgramParams{TenantID: tenantID, Enabled: p.Enabled, Config: config})
	if err != nil {
		return Program{}, pgtype.Timestamptz{}, fmt.Errorf("save loyalty program: %w", err)
	}
	p, err = parseProgram(row.Enabled, row.Config, row.UpdatedAt)
	return p, row.UpdatedAt, err
}
