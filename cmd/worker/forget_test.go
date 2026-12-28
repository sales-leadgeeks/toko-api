package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func TestForgetAccount(t *testing.T) {
	db := pgfixture.Open(t)
	user, _ := db.User()
	id := pgfixture.UUIDString(user)
	require.ErrorContains(t, forgetAccount(t.Context(), db.Pool, []string{"forget-acount", id}), "usage")
	require.ErrorContains(t, forgetAccount(t.Context(), db.Pool, []string{"forget-account", "x' OR 1=1"}), "not the id")
	require.Equal(t, 1, db.Int(`SELECT count(*) FROM users WHERE id = $1`, id))
	require.NoError(t, forgetAccount(t.Context(), db.Pool, []string{"forget-account", id}))
	require.Zero(t, db.Int(`SELECT count(*) FROM users WHERE id = $1`, id))
	require.ErrorContains(t, forgetAccount(t.Context(), db.Pool, []string{"forget-account", id}), "no such account")
}
