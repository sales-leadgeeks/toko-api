package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The SHA-1 test vectors of RFC 6238, appendix B, cut to six digits.
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471",
		1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		require.Equal(t, want, totpCode(secret, totpStep(time.Unix(unix, 0))), "at %d", unix)
	}
}

func TestTOTPAcceptsNeighbouringStepsOnly(t *testing.T) {
	secret, now := []byte("12345678901234567890"), time.Unix(1111111111, 0)
	for drift, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		step, ok := matchTOTP(secret, totpCode(secret, totpStep(now)+drift), now)
		require.Equal(t, want, ok, "drift %d", drift)
		if ok {
			require.Equal(t, totpStep(now)+drift, step)
		}
	}
	_, ok := matchTOTP(secret, "", now)
	require.False(t, ok)
}

func TestOTPAuthURL(t *testing.T) {
	require.Equal(t,
		"otpauth://totp/Toko%20Kita:a@example.test?algorithm=SHA1&digits=6&issuer=Toko+Kita&period=30&secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
		otpauthURL("Toko Kita", "a@example.test", []byte("12345678901234567890")))
}
