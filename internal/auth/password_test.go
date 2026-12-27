package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHashingIsBounded(t *testing.T) {
	release := make(chan struct{})
	for range cap(hashing) {
		started := make(chan struct{})
		go func() {
			_ = withHashing(context.Background(), func() error { close(started); <-release; return nil })
		}()
		<-started
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := hashPassword(ctx, "Contract-pass-1")
	require.ErrorIs(t, err, context.Canceled, "one more waits")
	close(release)

	hash, err := hashPassword(context.Background(), "Contract-pass-1")
	require.NoError(t, err)
	for password, want := range map[string]bool{"Contract-pass-1": true, "wrong": false} {
		matches, err := checkPassword(context.Background(), password, hash)
		require.NoError(t, err)
		require.Equal(t, want, matches)
	}
	matches, err := checkPassword(context.Background(), "any", "not a hash")
	require.NoError(t, err)
	require.False(t, matches)
}
