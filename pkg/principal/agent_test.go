package principal_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errAgentStoreRefuses reports the error that the spy store returns.
var errAgentStoreRefuses = errors.New("the store refuses the agent record")

// agentWriteSpy counts each agent record write that reaches the store, so a
// test proves that the service refuses an input before the store does.
type agentWriteSpy struct {
	*sqlite.Store

	calls atomic.Int32
	err   error
}

func (s *agentWriteSpy) CreateAgentRecord(
	ctx context.Context,
	p principal.Principal,
	sponsors []principal.AgentSponsor,
	record principal.AgentRecord,
	e audit.Entry,
) error {
	s.calls.Add(1)

	if s.err != nil {
		return s.err
	}

	return s.Store.CreateAgentRecord(ctx, p, sponsors, record, e)
}

// TestCreateAgentRefusesHostileInput sends each input that the store
// refuses too to the service: the service refuses it with ErrInvalid by
// itself, and no write reaches the store.
func TestCreateAgentRefusesHostileInput(t *testing.T) {
	t.Parallel()

	spy := &agentWriteSpy{Store: openStore(t), calls: atomic.Int32{}, err: nil}

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      spy,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	six := []string{"prn-a", "prn-b", "prn-c", "prn-d", "prn-e", "prn-f"}

	cases := []struct {
		name string
		in   principal.AgentInput
	}{
		{name: "no sponsor", in: principal.AgentInput{
			Subject: "dusty", Sponsors: nil, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "six sponsors", in: principal.AgentInput{
			Subject: "dusty", Sponsors: six, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a repeated sponsor", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a", "prn-a"}, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a sponsor that is not a principal ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"sponsor@example.com"}, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a creator that is not a principal ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "admin",
		}},
		{name: "an empty creator", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "",
		}},
		{name: "a fallback group that is not a group ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "prn-a", Creator: "prn-a",
		}},
		{name: "another subject", in: principal.AgentInput{
			Subject: "other", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "prn-a",
		}},
	}

	for _, tc := range cases {
		if _, err := svc.CreateAgent(t.Context(), testEntry(), tc.in); !errors.Is(err, principal.ErrInvalid) {
			t.Errorf("CreateAgent of %s = %v, want ErrInvalid", tc.name, err)
		}
	}

	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("store writes = %d, want 0: the service refuses each input by itself", n)
	}
}

// TestCreateAgentReturnsTheStoreError proves that CreateAgent returns the
// error of the store and no principal.
func TestCreateAgentReturnsTheStoreError(t *testing.T) {
	t.Parallel()

	storeErr := errAgentStoreRefuses
	spy := &agentWriteSpy{Store: openStore(t), calls: atomic.Int32{}, err: storeErr}

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      spy,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	in := principal.AgentInput{
		Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "prn-a",
	}

	p, err := svc.CreateAgent(t.Context(), testEntry(), in)
	if !errors.Is(err, storeErr) {
		t.Fatalf("CreateAgent = %v, want the store error", err)
	}

	var zero principal.Principal

	if p != zero {
		t.Fatalf("CreateAgent principal = %+v, want the zero principal", p)
	}

	if n := spy.calls.Load(); n != 1 {
		t.Fatalf("store writes = %d, want 1", n)
	}
}

// TestValidateRefusesSignInMethodsForAgent proves that Validate refuses a
// principal of the kind agent that a sign-in method or a directory sync
// made: Dusty comes from the model connect request only, with the source
// local.
func TestValidateRefusesSignInMethodsForAgent(t *testing.T) {
	t.Parallel()

	for _, source := range []principal.Source{
		principal.SourceOIDC,
		principal.SourceOAuth,
		principal.SourceLDAP,
		principal.SourceSCIM,
	} {
		p := principal.Principal{
			CreatedAt:   time.Unix(0, 0),
			UpdatedAt:   time.Unix(0, 0),
			DisabledAt:  time.Time{},
			ID:          "prn-agent-signin",
			Subject:     "dusty",
			DisplayName: "dusty",
			Kind:        principal.KindAgent,
			Source:      source,
			Namespace:   "",
			GroupCount:  0,
			BreakGlass:  false,
		}

		if err := p.Validate(); !errors.Is(err, principal.ErrInvalid) {
			t.Errorf("Validate of an agent with the source %q = %v, want ErrInvalid", source, err)
		}
	}

	local := principal.Principal{
		CreatedAt:   time.Unix(0, 0),
		UpdatedAt:   time.Unix(0, 0),
		DisabledAt:  time.Time{},
		ID:          "prn-agent-signin",
		Subject:     "dusty",
		DisplayName: "dusty",
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := local.Validate(); err != nil {
		t.Fatalf("Validate of an agent with the source local = %v, want nil", err)
	}

	if err := principal.ValidateSubject("dusty"); !errors.Is(err, principal.ErrReservedSubject) {
		t.Fatalf("ValidateSubject(dusty) = %v, want ErrReservedSubject", err)
	}

	person := principal.Principal{
		CreatedAt:   time.Unix(0, 0),
		UpdatedAt:   time.Unix(0, 0),
		DisabledAt:  time.Time{},
		ID:          "prn-person-dusty",
		Subject:     "dusty",
		DisplayName: "dusty",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := person.Validate(); !errors.Is(err, principal.ErrReservedSubject) {
		t.Fatalf("Validate of a person with the subject dusty = %v, want ErrReservedSubject", err)
	}

	other := local
	other.Subject = "other"

	if err := other.Validate(); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("Validate of an agent with the subject other = %v, want ErrInvalid", err)
	}
}
