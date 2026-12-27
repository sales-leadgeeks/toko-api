package loyalty

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
)

func TestPointsOfAnOrder(t *testing.T) {
	p := defaultProgram()
	for name, tc := range map[string]struct {
		goods    int64
		lifetime int32
		want     int32
	}{
		"below one unit":               {999, 0, 0},
		"nothing paid":                 {0, 0, 0},
		"rounded down":                 {1_999, 0, 1},
		"bronze":                       {100_000, 999, 100},
		"silver from its threshold":    {100_000, 1_000, 125},
		"the multiplier rounds down":   {3_000, 1_000, 3},
		"gold":                         {100_000, 5_000, 150},
		"platinum":                     {100_000, 20_000, 200},
		"more than a balance can hold": {math.MaxInt64, math.MaxInt32, math.MaxInt32},
	} {
		require.Equal(t, tc.want, p.points(tc.goods, tc.lifetime), name)
	}
	p.Earning = Earning{PointsPerAmount: 3, Amount: 10_000}
	require.EqualValues(t, 6, p.points(29_999, 0), "for every full amount")
	p.Earning = Earning{PointsPerAmount: maxPointsPerAmount, Amount: 1}
	require.EqualValues(t, math.MaxInt32, p.points(math.MaxInt64, 20_000))
}

func TestStanding(t *testing.T) {
	p := defaultProgram()
	require.Equal(t, standing{"bronze", 0, 1_000, "silver"}, p.standing(0))
	require.Equal(t, standing{"bronze", 99, 1_000, "silver"}, p.standing(999))
	require.Equal(t, standing{"silver", 0, 5_000, "gold"}, p.standing(1_000))
	require.Equal(t, standing{"gold", 50, 20_000, "platinum"}, p.standing(12_500))
	require.Equal(t, standing{tier: "platinum", progress: 100}, p.standing(math.MaxInt32))
	p.Tiers = p.Tiers[:1]
	require.Equal(t, standing{tier: "bronze", progress: 100}, p.standing(500))
}

func TestProgramValidation(t *testing.T) {
	require.NoError(t, defaultProgram().validate())
	for field, change := range map[string]func(*Program){
		"earning.pointsPerAmount":   func(p *Program) { p.Earning.PointsPerAmount = 0 },
		"earning.amount":            func(p *Program) { p.Earning.Amount = -1 },
		"referral.rewardPoints":     func(p *Program) { p.Referral.RewardPoints = maxRewardPoints + 1 },
		"referral.minOrderAmount":   func(p *Program) { p.Referral.MinOrderAmount = 0 },
		"referral.holdDays":         func(p *Program) { p.Referral.HoldDays = 0 },
		"referral.limit":            func(p *Program) { p.Referral.Limit = maxReferralLimit + 1 },
		"tiers":                     func(p *Program) { p.Tiers = nil },
		"tiers.0.minLifetimePoints": func(p *Program) { p.Tiers[0].MinLifetimePoints = 1 },
		"tiers.2.minLifetimePoints": func(p *Program) { p.Tiers[2].MinLifetimePoints = p.Tiers[1].MinLifetimePoints },
		"tiers.3.minLifetimePoints": func(p *Program) { p.Tiers[3].MinLifetimePoints = maxTierPoints + 1 },
		"tiers.1.multiplierBps":     func(p *Program) { p.Tiers[1].MultiplierBps = bpsUnit - 1 },
		"tiers.3.multiplierBps":     func(p *Program) { p.Tiers[3].MultiplierBps = 10*bpsUnit + 1 },
		"tiers.1.name":              func(p *Program) { p.Tiers[1].Name = "bronze" },
		"tiers.2.name":              func(p *Program) { p.Tiers[2].Name = "diamond" },
		"tiers.3.name":              func(p *Program) { p.Tiers[2].Name, p.Tiers[3].Name = "platinum", "gold" },
	} {
		p := defaultProgram()
		change(&p)
		var app *common.AppError
		require.True(t, errors.As(p.validate(), &app), field)
		require.Equal(t, "VALIDATION_ERROR", app.Code)
		require.Equal(t, map[string]any{"field": field}, app.Details)
	}
	p := defaultProgram()
	p.Tiers = append(p.Tiers, Tier{"diamond", 90_000, 30_000})
	require.Error(t, p.validate(), "five tiers")
}

func TestSavedProgramWithoutAStart(t *testing.T) {
	saved := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	at := pgtype.Timestamptz{Time: saved, Valid: true}
	p, err := parseProgram(true, []byte(`{"earning":{"pointsPerAmount":1,"amount":10},"tiers":[{"name":"bronze","minLifetimePoints":0,"multiplierBps":10000}]}`), at)
	require.NoError(t, err)
	require.Equal(t, saved, p.EnabledAt, "or orders of all times would earn points")
	require.False(t, p.Referral.Enabled)
	_, err = parseProgram(true, []byte(`{"earning":{"pointsPerAmount":1,"amount":0},"tiers":[]}`), at)
	require.Error(t, err)
}

func TestReferralCodes(t *testing.T) {
	seen := map[string]bool{}
	for range 1_000 {
		code := newCode()
		require.Len(t, code, codeLength)
		require.Empty(t, strings.Trim(code, codeAlphabet))
		require.False(t, seen[code])
		seen[code] = true
		require.Equal(t, code, normaliseCode("  "+strings.ToLower(code)+"\n"))
	}
	for _, malformed := range []string{"", "ABC", "ABCDEFGHJ", "ABCDEFG0", "ABCDEFG\x00", "ÄBCDEFG", "' OR 1=1", strings.Repeat("A", 1<<16)} {
		require.Empty(t, normaliseCode(malformed), malformed)
	}
}

func TestOnePersonInManySpellings(t *testing.T) {
	for _, email := range []string{"budi.s@gmail.com", "Budi.S+toko@Gmail.com", "bud.is@googlemail.com", " budis@gmail.com "} {
		require.Equal(t, "budis@gmail.com", normaliseEmail(email))
	}
	require.Equal(t, "budi.s@example.com", normaliseEmail("budi.s+x@example.com"), "dots count elsewhere")
	require.NotEqual(t, normaliseEmail("+a@example.com"), normaliseEmail("+b@example.com"))

	for _, phone := range []string{"081234567890", "+62 812-3456-7890", "62812 3456 7890", "0062 81234567890", "+62 (0) 812 3456 7890"} {
		require.Equal(t, "81234567890", normalisePhone(phone))
	}
	for _, junk := range []string{"", "-", "0800", "000000000000"} {
		require.Empty(t, normalisePhone(junk))
	}

	place := func(street, city, postcode string) address {
		return address{normaliseWords(street), normaliseWords(city), normaliseWords(postcode)}
	}
	home := place("Jl. Mawar No. 12, RT 01/RW 02", "Kota Bandung", "40111")
	for name, other := range map[string]address{
		"abbreviations": place("jalan mawar 12 rt.1 rw.2", "Bandung", "40111"),
		"no postcode":   place("JLN MAWAR NOMOR 12 RT 1 RW 2", "bandung", ""),
		"other city":    place("Jl Mawar 12 RT1 RW2", "Bandung Kidul", "40111"),
	} {
		require.True(t, home.same(other), name)
		require.True(t, other.same(home), name)
	}
	for name, other := range map[string]address{
		"next door":     place("Jl. Mawar No. 1 2, RT 01/RW 02", "Bandung", "40111"),
		"another place": place("Jl. Mawar No. 12, RT 01/RW 02", "Jakarta", "10110"),
		"no address":    {},
	} {
		require.False(t, home.same(other), name)
	}
	require.False(t, address{}.same(address{}))
}
