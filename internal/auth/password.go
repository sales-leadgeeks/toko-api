package auth

import (
	"context"
	"fmt"
	"sync"

	"github.com/alexedwards/argon2id"
)

// hashing bounds how many passwords are hashed at once. Each takes 64 MB, so many
// sign-ups or sign-ins at the same moment would use up the memory of the host.
var hashing = make(chan struct{}, 4)

func hashPassword(ctx context.Context, password string) (hash string, err error) {
	err = withHashing(ctx, func() error {
		hash, err = argon2id.CreateHash(password, argon2id.DefaultParams)
		return err
	})
	return hash, err
}

func checkPassword(ctx context.Context, password, hash string) (matches bool, err error) {
	err = withHashing(ctx, func() error {
		// A hash that cannot be read matches no password, and takes as long to say so.
		if _, _, _, err := argon2id.DecodeHash(hash); err != nil {
			hash = placeholderHash()
		}
		matches, _ = argon2id.ComparePasswordAndHash(password, hash)
		return nil
	})
	return matches, err
}

func withHashing(ctx context.Context, work func() error) error {
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("wait to hash a password: %w", ctx.Err())
	}
	defer func() { <-hashing }()
	return work()
}

// placeholderHash is a hash no password is known for.
var placeholderHash = sync.OnceValue(func() string {
	secret, err := generateToken(32)
	if err != nil {
		return ""
	}
	hash, _ := argon2id.CreateHash(secret, argon2id.DefaultParams)
	return hash
})
