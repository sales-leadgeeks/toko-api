package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Limiter implements a sliding window rate limiter backed by Redis sorted sets.
type Limiter struct {
	Client *redis.Client
	Prefix string
}

// Allow registers an event for the given key and returns whether it is within the limit.
func (l Limiter) Allow(ctx context.Context, key string, window time.Duration, max int) (allowed bool, remaining int, reset time.Time, err error) {
	_, allowed, remaining, reset, err = l.hold(ctx, key, window, max)
	return allowed, remaining, reset, err
}

// hold is Allow for an event that may turn out not to happen: undo takes it back.
func (l Limiter) hold(ctx context.Context, key string, window time.Duration, max int) (undo func(), allowed bool, remaining int, reset time.Time, err error) {
	undo = func() {}
	if l.Client == nil || max <= 0 || window <= 0 {
		return undo, true, max, time.Now().Add(window), nil
	}

	// Counted also when the client hangs up.
	ctx = context.WithoutCancel(ctx)
	now := time.Now()
	until := now.Add(window)
	score := float64(now.UnixNano())
	cutoff := float64(now.Add(-window).UnixNano())

	redisKey := l.Prefix + key
	member := fmt.Sprintf("%s:%s", key, uuid.NewString())

	pipe := l.Client.TxPipeline()
	pipe.ZRemRangeByScore(ctx, redisKey, "-inf", fmt.Sprintf("%f", cutoff))
	pipe.ZAdd(ctx, redisKey, redis.Z{Score: score, Member: member})
	countCmd := pipe.ZCard(ctx, redisKey)
	pipe.Expire(ctx, redisKey, window)
	if _, err = pipe.Exec(ctx); err != nil {
		return undo, false, 0, until, err
	}

	current := int(countCmd.Val())
	remaining = max - current
	if remaining < 0 {
		remaining = 0
	}
	allowed = current <= max
	if !allowed {
		// A refused request must not count. Otherwise demand just above the limit fills
		// the window with refusals, and nobody is served until it drops.
		err = l.Client.ZRem(ctx, redisKey, member).Err()
	}
	undo = func() { l.Client.ZRem(ctx, redisKey, member) }
	return undo, allowed, remaining, until, err
}

// Count returns how often key was registered in the window.
func (l Limiter) Count(ctx context.Context, key string, window time.Duration) (int64, error) {
	if l.Client == nil || window <= 0 {
		return 0, nil
	}
	ctx = context.WithoutCancel(ctx)
	return l.Client.ZCount(ctx, l.Prefix+key, fmt.Sprintf("%f", float64(time.Now().Add(-window).UnixNano())), "+inf").Result()
}
