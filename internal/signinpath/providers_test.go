package signinpath_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
)

// The providers of the cases: a sound one, a sound one that is off, a damaged one
// and a damaged one that is off.
const (
	sound      = "sound"
	soundOff   = "sound-off"
	damaged    = "damaged"
	damagedOff = "damaged-off"
)

// providersOf returns the Providers of the stored providers ids.
func providersOf(t *testing.T, ids ...string) signinpath.Providers {
	t.Helper()

	list := make([]session.ProviderConfig, 0, len(ids))

	for _, id := range ids {
		var p session.ProviderConfig

		p.ID, p.Mode, p.Issuer, p.DisplayName = id, session.ModeOIDC, "https://idp.example", id
		p.CreatedAt, p.UpdatedAt = time.Unix(1, 0).UTC(), time.Unix(1, 0).UTC()
		p.ClientID, p.SealedSecret, p.Version = "dustpan", []byte("sealed"), 1
		p.Enabled = id == sound || id == damaged

		if id == damaged || id == damagedOff {
			p.Unreadable = []string{session.SettingScopes}
		}

		if isDamaged := p.Validate() != nil; isDamaged != (id == damaged || id == damagedOff) {
			t.Fatalf("provider %s: damaged %v: %v", id, isDamaged, p.Validate())
		}

		list = append(list, p)
	}

	return signinpath.ProvidersOf(list)
}

// TestOnlyDamagedLeft is the table of the rule. Each case names the condition
// that it proves.
func TestOnlyDamagedLeft(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		before, after []string
		configured    []string
		want          bool
	}{
		{"the delete of the last sound one", []string{sound, damaged}, []string{damaged}, nil, true},
		{"the disable of the last sound one", []string{sound, damaged}, []string{soundOff, damaged}, nil, true},
		{"a change that damages the last sound one", []string{sound}, []string{damaged}, nil, true},
		{"a provider of the configuration", []string{sound, damaged}, []string{damaged}, []string{"okta"}, false},
		{"no sound one before", []string{damaged, damaged}, []string{damaged}, nil, false},
		{"a sound one stays", []string{sound, damaged}, []string{sound, damaged}, nil, false},
		{"the damaged one is off", []string{sound, damagedOff}, []string{damagedOff}, nil, false},
		{"no damaged one", []string{sound}, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			facts := signinpath.NewFacts(tc.configured, nil)
			if got := facts.OnlyDamagedLeft(providersOf(t, tc.before...), providersOf(t, tc.after...)); got != tc.want {
				t.Fatalf("only damaged left = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSignInValues proves the values that each SQL query of a store gets.
func TestSignInValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		static     *string
		stored     string
		configured []string
		ids        []string
		providers  string
		password   bool
	}{
		{"nothing", nil, "", nil, nil, "", true},
		{"a stored false", nil, "false", nil, nil, "", false},
		{"a static false over a stored true", new("false"), "true", nil, nil, "", false},
		{"an empty static value over a stored false", new(""), "false", nil, nil, "", true},
		{"sound and damaged ones", nil, "", nil, []string{sound, damaged, soundOff, damagedOff}, "\nsound\n", false},
		{"a damaged one", nil, "", nil, []string{damaged}, "", false},
		{"providers that are off", nil, "", nil, []string{soundOff, damagedOff}, "", true},
		{"a configured one beside a sound one", nil, "", []string{"okta"}, []string{sound}, "\nokta\n\nsound\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := signinpath.NewFacts(tc.configured, tc.static).SignIn(providersOf(t, tc.ids...), tc.stored)
			if want := (signinpath.SignIn{Providers: tc.providers, Password: tc.password}); got != want {
				t.Fatalf("values = %+v, want %+v", got, want)
			}
		})
	}
}

// errChange is the error of a change that fails.
var errChange = errors.New("change failed")

// TestKeepSoundFailsClosed proves that a read that fails refuses the change, and
// that the error of the change comes first.
func TestKeepSoundFailsClosed(t *testing.T) {
	t.Parallel()

	var none signinpath.Facts

	for _, tc := range []struct {
		change error
		want   error
		name   string
		fail   int
		ran    bool
	}{
		{name: "the first read", fail: 1, change: nil, want: localuser.ErrSignInPathUnavailable, ran: false},
		{name: "the second read", fail: 2, change: nil, want: localuser.ErrSignInPathUnavailable, ran: true},
		{name: "the change", fail: 0, change: errChange, want: errChange, ran: true},
		{name: "the rule", fail: 0, change: nil, want: signinpath.ErrOnlyDamagedLeft, ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reads, ran := 0, false

			read := func(context.Context) (signinpath.Providers, error) {
				reads++

				if reads == tc.fail {
					return signinpath.Providers{}, errReadDown
				}

				if ran {
					return providersOf(t, damaged), nil
				}

				return providersOf(t, sound, damaged), nil
			}

			err := signinpath.KeepSound(t.Context(), none, read,
				func() error { ran = true; return tc.change },
				func() error { return signinpath.ErrOnlyDamagedLeft },
			)
			if !errors.Is(err, tc.want) || ran != tc.ran {
				t.Fatalf("keep sound = %v, ran %v, want %v, %v", err, ran, tc.want, tc.ran)
			}
		})
	}

	if !errors.Is(signinpath.ErrOnlyDamagedLeft, localuser.ErrNoSignInPath) {
		t.Fatal("the refusal does not match localuser.ErrNoSignInPath")
	}
}

// TestKeepSoundRecoveryCannotLiftPasswordRefusal checks the independent
// password rule when a temporary administrator can remove a sound provider.
func TestKeepSoundRecoveryCannotLiftPasswordRefusal(t *testing.T) {
	t.Parallel()

	var none signinpath.Facts
	before := providersOf(t, sound, damaged)
	after := providersOf(t, damaged)
	current := before
	read := func(context.Context) (signinpath.Providers, error) { return current, nil }
	change := func() error { current = after; return localuser.ErrNoSignInPath }

	err := signinpath.KeepSound(t.Context(), none, read, change, func() error { return nil })
	if !errors.Is(err, localuser.ErrNoSignInPath) || errors.Is(err, signinpath.ErrOnlyDamagedLeft) {
		t.Fatalf("temporary administrator: got %v, want the password sign-in refusal", err)
	}
}
