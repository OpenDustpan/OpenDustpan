package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/session"
)

// providerHolders names who gives the people of a provider their reach.
type providerHolders struct {
	principals []string
	groups     []string
}

// reachHolders returns the principals and the groups that give the people of
// the provider id their reach.
func reachHolders(ctx context.Context, q *db.Queries, id string) (providerHolders, error) {
	principals, err := q.ListProviderReachPrincipals(ctx, session.SubjectPrefix(id))
	if err != nil {
		return providerHolders{}, fmt.Errorf("list principals of sign-in provider: %w", err)
	}

	groups, err := q.ListProviderReachGroups(ctx, db.ListProviderReachGroupsParams{
		ProviderID: id, Prefix: session.SubjectPrefix(id),
	})
	if err != nil {
		return providerHolders{}, fmt.Errorf("list groups of sign-in provider: %w", err)
	}

	return providerHolders{principals: principals, groups: groups}, nil
}
