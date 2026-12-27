package common

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBackgroundWaitsForItsWork(t *testing.T) {
	var b Background
	release, finished := make(chan struct{}), false
	b.Go(func() { panic("one job must not take the process down") })
	b.Go(func() { <-release; finished = true })

	short, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, b.Wait(short), context.DeadlineExceeded)

	close(release)
	require.NoError(t, b.Wait(context.Background()))
	require.True(t, finished)
}
