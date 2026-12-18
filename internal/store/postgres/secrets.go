package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ secret.KeyStore = (*Store)(nil)

// CreateKey implements secret.KeyStore with a fenced insert. It stores k
// unless a key for its scope exists, and returns the stored key either way,
// so concurrent first encryptions agree on one key.
func (s *Store) CreateKey(
	ctx context.Context, k secret.WrappedKey, fence namespace.Fence,
) (secret.WrappedKey, error) {
	row := codec.ToSecretKeyRow(k)

	var stored secret.WrappedKey

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		_, insertErr := q.CreateSecretKey(ctx, db.CreateSecretKeyParams{
			Namespace:   row.Namespace,
			StackID:     row.StackID,
			WrapperID:   row.WrapperID,
			Ciphertext:  row.Ciphertext,
			CreatedAtMs: row.CreatedAtMs,
		})
		if insertErr != nil {
			return fmt.Errorf("insert secret key: %w", insertErr)
		}

		got, err := q.GetSecretKey(ctx, db.GetSecretKeyParams{
			Namespace: row.Namespace,
			StackID:   row.StackID,
		})
		if err != nil {
			return fmt.Errorf("select stored secret key: %w", err)
		}

		stored = codec.FromSecretKeyRow(codec.SecretKeyRow{
			Namespace:   got.Namespace,
			StackID:     got.StackID,
			WrapperID:   got.WrapperID,
			Ciphertext:  got.Ciphertext,
			CreatedAtMs: got.CreatedAtMs,
		})

		return nil
	})
	if err != nil {
		return secret.WrappedKey{}, err
	}

	return stored, nil
}

// GetKey implements secret.KeyStore.
func (s *Store) GetKey(ctx context.Context, scope secret.Scope) (secret.WrappedKey, error) {
	row, err := s.queries.GetSecretKey(ctx, db.GetSecretKeyParams{
		Namespace: scope.Namespace.String(),
		StackID:   scope.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return secret.WrappedKey{}, secret.ErrKeyNotFound
	}

	if err != nil {
		return secret.WrappedKey{}, fmt.Errorf("select secret key: %w", err)
	}

	return codec.FromSecretKeyRow(codec.SecretKeyRow{
		Namespace:   row.Namespace,
		StackID:     row.StackID,
		WrapperID:   row.WrapperID,
		Ciphertext:  row.Ciphertext,
		CreatedAtMs: row.CreatedAtMs,
	}), nil
}

// GetKeys implements secret.KeyStore. The statement matches the namespaces
// and the stack IDs apart, so the adapter keeps only the rows of the scopes
// that the caller named.
func (s *Store) GetKeys(ctx context.Context, scopes []secret.Scope) ([]secret.WrappedKey, error) {
	if len(scopes) == 0 {
		return []secret.WrappedKey{}, nil
	}

	wanted := make(map[secret.Scope]struct{}, len(scopes))
	namespaces := make([]string, 0, len(scopes))
	stackIDs := make([]string, 0, len(scopes))

	for _, scope := range scopes {
		wanted[scope] = struct{}{}
		namespaces = append(namespaces, scope.Namespace.String())
		stackIDs = append(stackIDs, scope.ID)
	}

	rows, err := s.queries.GetSecretKeys(ctx, db.GetSecretKeysParams{Namespaces: namespaces, StackIds: stackIDs})
	if err != nil {
		return nil, fmt.Errorf("select secret keys: %w", err)
	}

	out := make([]secret.WrappedKey, 0, len(rows))

	for _, row := range rows {
		key := codec.FromSecretKeyRow(codec.SecretKeyRow{
			Namespace:   row.Namespace,
			StackID:     row.StackID,
			WrapperID:   row.WrapperID,
			Ciphertext:  row.Ciphertext,
			CreatedAtMs: row.CreatedAtMs,
		})

		// Defense in depth: the statement can return a key of another pair
		// of a namespace and a stack ID; the caller never gets it.
		if _, ok := wanted[key.Scope]; ok {
			out = append(out, key)
		}
	}

	return out, nil
}

// ListWrapperIDs implements secret.KeyStore.
func (s *Store) ListWrapperIDs(ctx context.Context) ([]string, error) {
	ids, err := s.queries.ListSecretWrapperIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("select wrapper IDs: %w", err)
	}

	if ids == nil {
		return []string{}, nil
	}

	return ids, nil
}
