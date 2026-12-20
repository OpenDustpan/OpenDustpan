package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// The stores below only meet the ports that signInCondition checks. The
// check reads the types and calls no method.
type (
	// conditionSessions is the session port under a name of its own, so a
	// store can embed it next to the namespace port.
	conditionSessions interface{ session.Store }
	// conditionBareStore keeps no sign-in providers and no sessions.
	conditionBareStore struct{ namespace.Store }
	// conditionSessionsStore keeps sessions and no sign-in providers.
	conditionSessionsStore struct {
		namespace.Store
		conditionSessions
	}
	// conditionProvidersStore keeps sign-in providers and no sessions.
	conditionProvidersStore struct {
		namespace.Store
		providerStores
	}
	// conditionFullStore keeps sign-in providers and sessions.
	conditionFullStore struct {
		conditionProvidersStore
		conditionSessions
	}
)

// TestSignInConditionOrder sends each store, session policy and public URL
// directly to signInCondition. A provider or the dev sign-in turns the sign-in
// on. Otherwise the first cause in the order of the specification is the
// answer: no providers, no sessions (or no session policy), no public URL,
// a public URL that is not usable.
func TestSignInConditionOrder(t *testing.T) {
	t.Parallel()

	policies := new(session.Policies)

	// Each fake meets exactly the ports that its name says, so each row
	// tests the order and not an accident of the types.
	for _, port := range []struct {
		name                string
		store               any
		sessions, providers bool
	}{
		{name: "bare", store: new(conditionBareStore), sessions: false, providers: false},
		{name: "sessions", store: new(conditionSessionsStore), sessions: true, providers: false},
		{name: "providers", store: new(conditionProvidersStore), sessions: false, providers: true},
		{name: "full", store: new(conditionFullStore), sessions: true, providers: true},
	} {
		_, sessions := port.store.(session.Store)
		_, providers := port.store.(providerStores)

		if sessions != port.sessions || providers != port.providers {
			t.Fatalf("%s store: sessions %t, providers %t", port.name, sessions, providers)
		}
	}

	cases := []struct {
		name      string
		store     namespace.Store
		policies  *session.Policies
		publicURL string
		want      consolesignin.Condition
	}{
		{"no providers, no sessions, no URL", new(conditionBareStore), nil, "", consolesignin.NoProviders},
		{
			"no providers before no sessions",
			new(conditionSessionsStore),
			policies, "https://dustpan.example",
			consolesignin.NoProviders,
		},
		{"no sessions before no public URL", new(conditionProvidersStore), policies, "", consolesignin.NoSessions},
		{"no session policy", new(conditionFullStore), nil, "https://dustpan.example", consolesignin.NoSessions},
		{"no public URL before an unusable one", new(conditionFullStore), policies, "", consolesignin.NoPublicURL},
		{
			"public URL with http on a host that is not loopback",
			new(conditionFullStore),
			policies,
			"http://dustpan.example", consolesignin.PublicURLNotUsable,
		},
		{
			"public URL that does not parse",
			new(conditionFullStore),
			policies, "https://dustpan.example/%zz",
			consolesignin.PublicURLNotUsable,
		},
		{"usable public URL", new(conditionFullStore), policies, "https://dustpan.example", consolesignin.Stored},
	}

	for _, tc := range cases {
		cfg := new(settings)
		cfg.namespaceStore = tc.store
		cfg.publicURL = tc.publicURL

		if got := signInCondition(cfg, tc.policies); got != tc.want {
			t.Errorf("%s: signInCondition = %q, want %q", tc.name, got, tc.want)
		}
	}
}
