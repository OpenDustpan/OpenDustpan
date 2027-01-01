package gate_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// claimTime is the clock of the claim tests. The tests never read the wall clock.
func claimTime() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }

type claimSubjects struct {
	claim      *gate.JobClaim
	credential gate.CredentialKind
	kind       gate.PrincipalKind
}

func (s claimSubjects) Subject(_ context.Context, p identity.Principal) (gate.Subject, error) {
	return gate.Subject{
		ID:                p.Subject,
		PrincipalID:       "",
		GroupIDs:          nil,
		Kind:              s.kind,
		Credential:        s.credential,
		AuthAt:            claimTime(),
		BreakGlassAccount: false, Housekeeping: false,
		Job: s.claim,
	}, nil
}

func newClaimEnv(t *testing.T, subjects gate.SubjectSource) swEnv {
	t.Helper()
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})
	nss, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}
	if _, err = nss.Create(t.Context(), "acme"); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	fence, err := swFences{nss: nss}.Fence(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	w := workspace.Workspace{
		NamespaceID:  "",
		CreatedAt:    claimTime(),
		UpdatedAt:    claimTime(),
		Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		LastRelease:  workspace.NoRelease(),
		ID:           workspace.ID("ws-test-web"),
		Ref:          workspace.Ref{Namespace: "acme", Name: "web"},
		Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
		Revision:     1,
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}
	if err = st.CreateWorkspace(t.Context(), w, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	svc, err := gate.NewService(gate.ServiceConfig{
		Engine:     cedargo.New(cedargo.WithAccessActions("unit:read", "unit:write")),
		Store:      st,
		Producers:  nil,
		Units:      swUnits{collections: nil, labels: nil},
		Subjects:   subjects,
		Fences:     swFences{nss: nss},
		Namespaces: swFences{nss: nss}.NamespaceNames,
		KindReader: fixedKind("production"),
		IsDev:      principalpkg.IsDevSubject,
		BreakGlass: nil,
		Authorizer: nil,
		Now:        claimTime,
		Log:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("gate service: %v", err)
	}
	return swEnv{svc: svc, store: st, fence: fence}
}

// guardClaimLock runs a lock of unit as the principal alice and returns the error of the guard.
func guardClaimLock(t *testing.T, e swEnv, unit identity.Object) error {
	t.Helper()
	_, err := e.svc.GuardStateWrite(t.Context(), gate.StateWrite{
		Principal: principal("alice", false), Unit: unit, Operation: gate.OperationLock,
		Action: identity.ActionUnitWrite, Source: gate.SourceCLI, PlanLock: false, State: nil, BreakGlass: "",
	})
	return err
}

func checkClaimRefusal(t *testing.T, err error) {
	t.Helper()
	refusal, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || !errors.Is(err, gate.ErrLimited) {
		t.Fatalf("GuardStateWrite() = %v, want refusal wrapping ErrLimited", err)
	}
	if !slices.ContainsFunc(refusal.Messages, func(m string) bool { return strings.Contains(m, "ref-limit") }) {
		t.Fatalf("messages = %q, want limit name", refusal.Messages)
	}
}

// refLimitCase is one case of TestStateWriteLimitReadsTokenClaims.
type refLimitCase struct {
	name       string
	subject    gate.SubjectSource
	wantDenied bool
}

func runRefLimitCase(t *testing.T, tc refLimitCase) {
	t.Helper()
	web := swUnit(t, "web")
	refLimit := `forbid (principal, action == OpenDustpan::Action::"unit:write", resource) unless { context.refProtected };`
	e := newClaimEnv(t, tc.subject)
	e.putLimit(t, swUnitScope(t, "web"), "ref-limit", refLimit)
	err := guardClaimLock(t, e, web)
	if tc.wantDenied {
		checkClaimRefusal(t, err)
		return
	}
	if err != nil {
		t.Fatalf("GuardStateWrite() = %v, want nil", err)
	}
}

func TestStateWriteLimitReadsTokenClaims(t *testing.T) {
	t.Parallel()

	cases := []refLimitCase{
		{
			name: "protected ref is allowed",
			subject: claimSubjects{
				kind: gate.PrincipalService, credential: gate.CredentialJobToken,
				claim: &gate.JobClaim{
					Job:          "j1",
					Phase:        "apply",
					PassedApply:  true,
					Units:        []identity.Object{withTestID(swUnit(t, "web"))},
					Ref:          "main",
					RefProtected: true,
					EventSource:  "api",
				},
			},
			wantDenied: false,
		},
		{
			name: "unprotected ref is refused",
			subject: claimSubjects{
				kind: gate.PrincipalService, credential: gate.CredentialJobToken,
				claim: &gate.JobClaim{
					Job:          "j2",
					Phase:        "apply",
					PassedApply:  true,
					Units:        []identity.Object{withTestID(swUnit(t, "web"))},
					Ref:          "feature/x",
					RefProtected: false,
					EventSource:  "api",
				},
			},
			wantDenied: true,
		},
		{
			name: "subject with no job is refused",
			subject: claimSubjects{
				kind: gate.PrincipalPerson, credential: gate.CredentialSession, claim: nil,
			},
			wantDenied: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRefLimitCase(t, tc)
		})
	}
}

func TestAccessFactsClaims_HostileInput(t *testing.T) {
	t.Parallel()

	web := swUnit(t, "web")

	cases := []struct {
		name    string
		subject gate.SubjectSource
		policy  string
		wantErr bool
	}{
		{
			name: "session credential gives zero facts even with a claim",
			subject: claimSubjects{
				kind: gate.PrincipalPerson, credential: gate.CredentialSession,
				claim: &gate.JobClaim{
					Job: "j1", Phase: "apply", PassedApply: true, Units: []identity.Object{withTestID(web)},
					Ref: "main", RefProtected: true, EventSource: "api",
				},
			},
			policy:  `forbid (principal, action, resource) unless { context.refProtected };`,
			wantErr: true,
		},
		{
			name: "empty ref gives refProtected false",
			subject: claimSubjects{
				kind: gate.PrincipalService, credential: gate.CredentialJobToken,
				claim: &gate.JobClaim{
					Job: "j2", Phase: "apply", PassedApply: true, Units: []identity.Object{withTestID(web)},
					Ref: "", RefProtected: false, EventSource: "api",
				},
			},
			policy:  `forbid (principal, action, resource) unless { context.refProtected };`,
			wantErr: true,
		},
		{
			name: "limit reads ref",
			subject: claimSubjects{
				kind: gate.PrincipalService, credential: gate.CredentialJobToken,
				claim: &gate.JobClaim{
					Job: "j3", Phase: "apply", PassedApply: true, Units: []identity.Object{withTestID(web)},
					Ref: "refs/heads/main", RefProtected: true, EventSource: "api",
				},
			},
			policy:  `forbid (principal, action, resource) unless { context.ref == "refs/heads/main" };`,
			wantErr: false,
		},
		{
			name: "limit reads eventSource",
			subject: claimSubjects{
				kind: gate.PrincipalService, credential: gate.CredentialJobToken,
				claim: &gate.JobClaim{
					Job: "j4", Phase: "apply", PassedApply: true, Units: []identity.Object{withTestID(web)},
					Ref: "main", RefProtected: true, EventSource: "forge",
				},
			},
			policy:  `forbid (principal, action, resource) unless { context.eventSource == "forge" };`,
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newClaimEnv(t, tc.subject)
			e.putLimit(t, swUnitScope(t, "web"), "c-limit", tc.policy)
			err := guardClaimLock(t, e, web)
			if tc.wantErr {
				if !errors.Is(err, gate.ErrLimited) {
					t.Fatalf("GuardStateWrite() = %v, want ErrLimited", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GuardStateWrite() = %v, want nil", err)
			}
		})
	}
}

func TestAccessFactsFields(t *testing.T) {
	t.Parallel()
	_ = gate.AccessFacts{
		Schema:         gate.SchemaVersion{Subject: "", Major: 0, Minor: 0},
		Principal:      gate.PrincipalFacts{Kind: "", Credential: ""},
		AuthAgeSeconds: 0,
		Unit:           gate.AccessUnitFacts{Collection: "", Labels: nil},
		Ref:            "main",
		RefProtected:   true,
		EventSource:    "api",
	}
	_ = gate.JobClaim{
		Job: "j", Phase: "apply", PassedApply: true, Units: nil,
		Ref: "main", RefProtected: true, EventSource: "api",
	}
}
