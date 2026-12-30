package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestGateConfigServiceRunsTheStepCheck proves that the gate configuration
// service of the server asks the step check of the request. Without the check, a
// session with a recent sign-in cannot delete an ownership rule.
func TestGateConfigServiceRunsTheStepCheck(t *testing.T) {
	t.Parallel()

	// A server with no settings store always requires the step.
	cfg := notifyWiringSettings(t)

	st, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no gates")
	}

	namespaces, err := namespace.NewService(namespace.Config{
		Store: cfg.namespaceStore, Now: nil, Installation: "test",
	})
	if err != nil {
		t.Fatalf("namespace.NewService() = %v", err)
	}

	svc, err := newGateConfigService(cfg, namespaces, nil, nil)
	if err != nil {
		t.Fatalf("newGateConfigService() = %v", err)
	}

	if svc == nil {
		t.Fatal("newGateConfigService() = nil, want a service")
	}

	entry := audit.Entry{
		At:            cfg.now(),
		Namespace:     audit.ServerScope,
		Subject:       "alice",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "installation:manage-gates",
		Object:        string(audit.ServerScope),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
	rule := gate.OwnershipRule{
		Scope: gate.InstallationScope(), ID: "owners", Version: 0, Mode: gate.ModeEvaluate, Paths: nil, When: nil,
		Approvers: gate.Approvers{
			MachineIDs: nil, HumansOnly: false,
			Groups: nil, GroupIDs: nil, Users: []string{"bob"}, UnitOwners: false, UserIDs: nil,
		},
		Count: 1, FreshAuth: gate.NoFreshAuth(), Reads: nil,
	}

	version, err := st.OwnershipRules().
		Put(t.Context(), rule, 0, namespace.Fence{Namespace: "", FailoverVersion: 0}, entry)
	if err != nil {
		t.Fatalf("Put() = %v", err)
	}

	ref := gate.ObjectRef{Scope: rule.Scope, ID: rule.ID, Version: version}
	var in sessionauth.SignIn
	in.At, in.Provider = cfg.now(), "test"

	recent := sessionauth.WithSession(t.Context(), in)

	if err := svc.DeleteOwnershipRule(recent, ref, entry); !errors.Is(err, gate.ErrFreshRequired) {
		t.Errorf("DeleteOwnershipRule(recent sign-in only) = %v, want ErrFreshRequired", err)
	}

	stepped := sessionauth.WithStepCheck(recent, func() error { return nil })
	if err := svc.DeleteOwnershipRule(stepped, ref, entry); err != nil {
		t.Errorf("DeleteOwnershipRule(fresh step) = %v, want nil", err)
	}
}
