package signinpath

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
)

// ErrOnlyDamagedLeft refuses a write that takes the last identity provider that
// can sign a person in while an enabled provider with damage stays. The password
// sign-in is off beside an enabled provider, also beside a damaged one, whatever
// the value of localuser.SettingEnabled is. It matches localuser.ErrNoSignInPath.
// Code rule: a damaged provider cannot replace a working sign-in path.
var ErrOnlyDamagedLeft = fmt.Errorf(
	"%w: the last sound identity provider would go while an enabled damaged one stays", localuser.ErrNoSignInPath,
)

// Providers says which stored identity providers can sign a person in. The SQL
// of a store cannot say it: only session.ProviderConfig.Validate knows if the
// settings of a provider have damage. So a store reads the providers in the
// transaction of its write and gives them to ProvidersOf.
type Providers struct {
	// sound holds the IDs of the enabled providers with no damage.
	sound []string
	// damaged is true when an enabled provider has damage.
	damaged bool
}

// ProvidersOf returns the Providers of the stored providers list.
func ProvidersOf(list []session.ProviderConfig) Providers {
	p := Providers{sound: nil, damaged: false}

	for i := range list {
		switch {
		case list[i].CanSignIn():
			p.sound = append(p.sound, list[i].ID)
		case list[i].Enabled:
			p.damaged = true
		default: // A provider that is off signs nobody in and changes no other way in.
		}
	}

	return p
}

// CountSound returns the count of the providers that can sign a person in.
func (p Providers) CountSound() int64 { return int64(len(p.sound)) }

// OnlyDamagedLeft reports whether a write that changed the stored providers from
// before to after took the last one that can sign a person in, while an enabled
// one with damage stays. It is false when before has no sound provider, so the
// removal of a damaged one always passes, and when the configuration has a
// provider.
func (f Facts) OnlyDamagedLeft(before, after Providers) bool {
	return f.providers == "" && len(before.sound) > 0 && len(after.sound) == 0 && after.damaged
}

// SignIn is what a SQL query needs to say who can sign in. Each query of a store
// that says it takes the values of one SignIn.
type SignIn struct {
	// Providers holds the ID of each identity provider that can sign a person
	// in, in the form of JoinIDs: those of the configuration and the sound
	// stored ones.
	Providers string
	// Password is true when a local user can sign in with a password: the
	// installation has no identity provider, not even a damaged one, and the
	// setting localuser.SettingEnabled is not "false".
	Password bool
}

// SignIn returns the values for the stored providers p and the stored value of
// localuser.SettingEnabled, which is "" when the database holds none. The static
// value of f wins over it.
func (f Facts) SignIn(p Providers, stored string) SignIn {
	value := stored
	if f.static != "" {
		value = f.static
	}

	none := f.providers == "" && len(p.sound) == 0 && !p.damaged

	return SignIn{Providers: f.providers + JoinIDs(p.sound), Password: none && value != valueOff}
}

// KeepSound runs change and refuses it when it takes the last stored provider
// that can sign a person in while an enabled one with damage stays. read reads
// the stored providers in the transaction of the change. onlyDamaged decides
// whether the caller can make that change. An exception never cancels a
// refusal of the password sign-in rule.
func KeepSound(
	ctx context.Context, f Facts, read func(ctx context.Context) (Providers, error), change, onlyDamaged func() error,
) error {
	before, err := read(ctx)
	if err != nil {
		return fmt.Errorf("%w: read the providers: %w", localuser.ErrSignInPathUnavailable, err)
	}

	// A provider write can already have failed the password sign-in rule.
	// Read its result in this transaction to give the more specific refusal
	// when a change to the password setting alone cannot help.
	changeErr := change()
	if changeErr != nil && !errors.Is(changeErr, localuser.ErrNoSignInPath) {
		return changeErr
	}

	after, err := read(ctx)
	if err != nil {
		return fmt.Errorf("%w: read the providers: %w", localuser.ErrSignInPathUnavailable, err)
	}

	if f.OnlyDamagedLeft(before, after) {
		if refusal := onlyDamaged(); refusal != nil {
			return refusal
		}
	}

	return changeErr
}
