//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// tokenWarningKind and tokenWarningVersion name the hourly check for tokens
// that expire soon, as the server registers it.
const (
	tokenWarningKind    durable.Kind = "token-expiry-warning"
	tokenWarningVersion              = 1
)

var (
	errNoDurableOperations = errors.New("the store keeps no durable operations")
	errNoTokens            = errors.New("the store keeps no access tokens")
)

// SeedServiceToken stores an access token of the service principal principalID
// that somebody made 60 days ago and that expires after left, with the ID id and the name name. It returns the
// digest that the store keeps. A create through the API needs a fresh sign-in,
// which the server with its own listener does not have, so this is a direct
// store write. Nobody knows a secret of the token.
func (e *Env) SeedServiceToken(
	ctx context.Context, tb testing.TB, principalID, id, name string, left time.Duration,
) string {
	tb.Helper()

	at := time.Now().UTC().Truncate(time.Millisecond)
	never := time.Time{}
	tok := accesstoken.Token{
		LastUsedAt: never, RevokedAt: never, DisabledAt: never, ReplacedBy: "",
		CreatedAt: at.AddDate(0, 0, -60), ExpiresAt: at.Add(left), ID: id, PrincipalID: principalID, Name: name,
		Kind: accesstoken.KindService, CreatedBy: "e2e-token-seed", MakerID: MemberPrincipalID,
	}
	digest := accesstoken.Digest(sha256.Sum256([]byte(tb.Name() + id)))

	e.withStore(ctx, tb, func(st namespace.Store) error {
		tokens, ok := st.(accesstoken.Store)
		if !ok {
			return errNoTokens
		}

		err := tokens.CreateToken(
			ctx,
			tok,
			digest,
			storetest.ServerChange(at, "token:"+id),
			accesstokentest.AllowFixture,
		)
		if err != nil {
			return fmt.Errorf("store the token: %w", err)
		}

		return nil
	})

	return digest.String()
}

// StartTokenWarnings starts one run of the hourly check for tokens that expire
// soon, with the start key key. The runner of the server runs it. No route
// starts the check and its interval is one hour, so this is a direct store
// write, the one that a due tick of the schedule makes.
func (e *Env) StartTokenWarnings(ctx context.Context, tb testing.TB, key string) {
	tb.Helper()

	req := durable.StartRequest{Key: key, Kind: tokenWarningKind, Version: tokenWarningVersion, Input: nil}

	e.withStore(ctx, tb, func(st namespace.Store) error {
		var ops durable.Store

		switch s := st.(type) {
		case *sqlite.Store:
			ops = s.DurableOperations()
		case *postgres.Store:
			ops = s.DurableOperations()
		default:
			return errNoDurableOperations
		}

		if _, _, err := ops.Start(ctx, req); err != nil {
			return fmt.Errorf("start the token check: %w", err)
		}

		return nil
	})
}
