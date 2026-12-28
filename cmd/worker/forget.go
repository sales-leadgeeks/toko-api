package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/privacy"
)

// forgetAccount deletes the account of a customer as DELETE /users/me does, without a mail:
// after a restore, or for somebody who asks by another way.
func forgetAccount(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	if len(args) != 2 || args[0] != "forget-account" {
		return errors.New("usage: worker forget-account <user id>; without arguments the worker runs")
	}
	user, ok := common.ParseUUID(args[1])
	if !ok {
		return fmt.Errorf("%q is not the id of a user", args[1])
	}
	// After a restore there are two databases, and the wrong one would look right.
	fmt.Printf("database %s\n", pool.Config().ConnConfig.Database)
	q := dbgen.New(pool)
	err := (&privacy.Service{Pool: pool, Q: q}).Delete(ctx, user)
	var refused *common.AppError
	if errors.As(err, &refused) && refused.Code == "UNAUTHORIZED" {
		return errors.New("there is no such account")
	}
	if err != nil {
		return err
	}
	// As the request of the customer would: after a restore the audit log says who has to
	// be deleted again.
	if err := q.NoteForgottenAccount(ctx, user); err != nil {
		return fmt.Errorf("the account is deleted, but the audit log does not have it; write down the id: %w", err)
	}
	return nil
}
