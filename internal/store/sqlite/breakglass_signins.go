package sqlite

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.BreakGlassSignInReader = (*Store)(nil)

// LastBreakGlassSignIns implements principal.BreakGlassSignInReader. The
// query reads only the rows of live break-glass persons of the installation,
// so a person that is not a break-glass account has no key.
func (s *Store) LastBreakGlassSignIns(ctx context.Context) (map[string]time.Time, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListBreakGlassSignIns(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the break-glass sign-ins: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	out := make(map[string]time.Time, len(rows))
	for i := range rows {
		out[rows[i].ID] = codec.FromMillis(rows[i].LastSignInAtMs)
	}

	return out, nil
}
