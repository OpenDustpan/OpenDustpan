package gate_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// reachCheck is the type of the LimitGroups check of a config service.
type reachCheck = func(ctx context.Context, caller identity.Principal, text string) error

// allowReach lets every author name a group.
func allowReach(context.Context, identity.Principal, string) error { return nil }

// fakeReach returns a check that answers err and records the caller and the
// text of its call.
func fakeReach(err error, caller *identity.Principal, text *string) reachCheck {
	return func(_ context.Context, c identity.Principal, s string) error {
		*caller = c
		*text = s

		return err
	}
}

// callerPrincipal is the author of the writes of the tests.
func callerPrincipal() identity.Principal {
	return principal("bo", false)
}

// errDecision is the error of an access decision that fails.
var errDecision = errors.New("decision failed")

// TestPutAccessLimitChecksTheGroupReach sends each answer of the group check
// straight to the service, as if the route skipped its own check. A refused
// or undecided check stores nothing, and so does a service with no check.
func TestPutAccessLimitChecksTheGroupReach(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		reach   func(caller *identity.Principal, text *string) reachCheck
		want    error
		writes  int
		checked bool
	}{
		{
			name: "an author who may manage groups saves the limit",
			reach: func(c *identity.Principal, s *string) reachCheck {
				return fakeReach(nil, c, s)
			},
			want: nil, writes: 1, checked: true,
		},
		{
			name: "an author who may not manage groups is refused",
			reach: func(c *identity.Principal, s *string) reachCheck {
				return fakeReach(gate.ErrLimitGroupReach, c, s)
			},
			want: gate.ErrLimitGroupReach, writes: 0, checked: true,
		},
		{
			name: "a decision that fails is unavailable, not a refusal of the author",
			reach: func(c *identity.Principal, s *string) reachCheck {
				return fakeReach(errors.Join(gate.ErrUnavailable, errDecision), c, s)
			},
			want: gate.ErrUnavailable, writes: 0, checked: true,
		},
		{
			name: "a text whose groups cannot be read is refused",
			reach: func(c *identity.Principal, s *string) reachCheck {
				return fakeReach(gate.ErrLimitMembership, c, s)
			},
			want: gate.ErrLimitMembership, writes: 0, checked: true,
		},
		{
			name:  "a service with no group check refuses every save",
			reach: func(*identity.Principal, *string) reachCheck { return nil },
			want:  gate.ErrUnavailable, writes: 0, checked: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				caller identity.Principal
				text   string
			)

			st := &objectStore{
				Store: nil, writes: nil, stored: nil, gates: recordedGates{Objects: nil, store: nil},
				limits: nil, limitsErr: nil, checked: nil,
			}

			svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
				Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{}, Users: nil,
				Engine: &fakeEngine{
					Engine: nil, diags: nil, err: nil, membershipErr: nil, checks: nil, schema: nil,
				},
				LimitGroups: tc.reach(&caller, &text),
				Managers:    callerManages{}, Fresh: nil, Now: configNow,
			})
			if err != nil {
				t.Fatalf("NewConfigService() = %v", err)
			}

			limit := goodLimit(gate.NamespaceScope("acme"))

			_, err = svc.PutAccessLimit(t.Context(), limit, 0, callerPrincipal(), callerEntry())
			checkReachSave(t, err, tc.want, len(st.writes), tc.writes)

			if tc.checked && (caller.Subject != "bo" || text != limit.Policy) {
				t.Fatalf("the group check got caller %q and text %q, want bo and the policy", caller.Subject, text)
			}
		})
	}
}

// checkReachSave fails unless err wraps want, an undecided check does not
// read as a refusal of the author, and the save made wantWrites writes.
func checkReachSave(t *testing.T, err, want error, writes, wantWrites int) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("PutAccessLimit() = %v, want %v", err, want)
	}

	if want != nil && errors.Is(err, gate.ErrLimitGroupReach) != errors.Is(want, gate.ErrLimitGroupReach) {
		t.Fatalf("PutAccessLimit() = %v: an undecided check must not read as a refusal of the author", err)
	}

	if writes != wantWrites {
		t.Fatalf("PutAccessLimit() writes = %d, want %d", writes, wantWrites)
	}
}
