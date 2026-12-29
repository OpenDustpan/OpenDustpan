// This test stays in package mfasvc: it calls the unexported method coverReach
// and builds Service with its unexported fields (reach and the others). No
// exported method reaches the empty-ID check alone, without an earlier check
// that would hide it.

package mfasvc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// readSpy is every port of a reach config. It counts each read and answers
// that nothing exists, so a reach read with an empty ID would succeed with an
// empty reach.
type readSpy struct {
	reads *atomic.Int32
}

func (s readSpy) GrantsOf(_ context.Context, _ access.Subject) ([]access.Grant, error) {
	s.reads.Add(1)

	return nil, nil
}

func (s readSpy) GrantsOfSubjects(_ context.Context, _ []access.Subject) ([]access.Grant, error) {
	s.reads.Add(1)

	return nil, nil
}

func (s readSpy) RoleGrantedBelowInstallation(_ context.Context, _ string) (bool, error) {
	s.reads.Add(1)

	return false, nil
}

func (s readSpy) RoleGrantedOnPrincipal(_ context.Context, _ string) (bool, error) {
	s.reads.Add(1)

	return false, nil
}

func (s readSpy) CreateRole(_ context.Context, _ access.Role, _ audit.Entry) error {
	s.reads.Add(1)

	return access.ErrInvalid
}

func (s readSpy) GetRole(_ context.Context, _ string) (access.Role, error) {
	s.reads.Add(1)

	return access.Role{}, access.ErrNotFound
}

func (s readSpy) GetRoles(_ context.Context, _ []string) ([]access.Role, error) {
	s.reads.Add(1)

	return nil, nil
}

func (s readSpy) ListRoles(_ context.Context) ([]access.Role, error) {
	s.reads.Add(1)

	return nil, nil
}

func (s readSpy) UpdateRole(_ context.Context, _ access.Role, _ audit.Entry, _ access.GrantCheck) error {
	s.reads.Add(1)

	return access.ErrNotFound
}

func (s readSpy) DeleteRole(_ context.Context, _ string, _ audit.Entry) error {
	s.reads.Add(1)

	return access.ErrNotFound
}

func (s readSpy) SubjectsOf(_ context.Context, _ string) ([]access.Subject, error) {
	s.reads.Add(1)

	return nil, nil
}

func (s readSpy) GetPrincipal(_ context.Context, _ string) (principal.Principal, error) {
	s.reads.Add(1)

	return principal.Principal{}, principal.ErrNotFound
}

func (s readSpy) ListNamespacePrincipals(
	_ context.Context, _ namespace.Name, _ principal.Query,
) ([]principal.Principal, int64, error) {
	s.reads.Add(1)

	return nil, 0, nil
}

// TestCoverReachRefusesAnEmptyID proves that coverReach refuses an empty
// holder and an empty target with mfa.ErrOutsideReach before it reads any
// reach. The service has a reach config, so the refusal is not the one of a
// missing config, and the spy answers every read, so without the check the
// compare of two empty reaches would pass.
func TestCoverReachRefusesAnEmptyID(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		holder string
		target string
	}{
		{name: "an empty holder", holder: "", target: "prn-x"},
		{name: "an empty target", holder: "prn-x", target: ""},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			reads := new(atomic.Int32)
			spy := readSpy{reads: reads}
			s := &Service{
				store: nil, used: nil, rp: nil, audit: nil, now: nil, log: nil, authz: nil,
				reach: &access.ReachConfig{
					Grants: spy, Roles: spy, Callers: spy, Principals: spy, Collections: nil, Units: nil,
					Settings: access.FixedSettings(true),
					Now:      nil,
				},
				freshWindow: nil, watch: nil, principals: nil, lanes: nil, glass: nil, failures: nil, decoy: nil,
			}

			err := s.coverReach(t.Context(), row.holder, row.target)
			if !errors.Is(err, mfa.ErrOutsideReach) {
				t.Fatalf("coverReach(%q, %q) = %v, want mfa.ErrOutsideReach", row.holder, row.target, err)
			}

			if got := reads.Load(); got != 0 {
				t.Fatalf("reach reads = %d, want 0: an empty ID must stop before a read", got)
			}
		})
	}
}
