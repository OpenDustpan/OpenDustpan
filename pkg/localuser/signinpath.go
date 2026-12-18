package localuser

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/setting"
)

// ErrNoSignInPath reports a state, or a change, that leaves the password
// sign-in at "false" while the installation has no identity provider. Nobody
// could then sign in to the console, and an access token cannot give the
// fresh step that a change back needs.
var ErrNoSignInPath = errors.New(
	"the password sign-in is off and the installation has no identity provider, so nobody could sign in",
)

// ErrSignInPathUnavailable reports that the server cannot read what the rule
// of a sign-in path needs. The rule fails closed on it: the change does not
// run.
var ErrSignInPathUnavailable = errors.New("the server cannot check that a sign-in path remains")

// SignInPathReader reads, in the transaction of a write, what the rule of a
// sign-in path needs. A store implements it on the queries of its
// transaction, so the rule reads the rows that the write commits with.
type SignInPathReader interface {
	// PasswordSignInStored returns the database value of SettingEnabled of
	// the installation. found is false when the database holds no value.
	PasswordSignInStored(ctx context.Context) (value string, found bool, err error)
	// CountEnabledSignInProviders returns the count of the enabled sign-in
	// providers that the store keeps.
	CountEnabledSignInProviders(ctx context.Context) (int64, error)
}

// SignInPath is what the configuration of the server gives to the rule of a
// sign-in path: whether the configuration sets an identity provider, and the
// value of SettingEnabled in the static layer.
//
// The zero value is the strictest rule: no identity provider of the
// configuration and no static value. It never allows a change that a value
// of NewSignInPath refuses.
type SignInPath struct {
	static     string
	configured bool
	locked     bool
}

// NewSignInPath returns the rule for a configuration. configured is true when
// the configuration sets an identity provider (an OIDC provider or an LDAP
// provider). static is the value of SettingEnabled in the static layer, or
// nil when the static layer does not set it.
func NewSignInPath(configured bool, static *string) SignInPath {
	p := SignInPath{static: "", configured: configured, locked: false}

	if static != nil {
		p.static, p.locked = *static, true
	}

	return p
}

// Check returns ErrNoSignInPath when the rows that r reads leave no sign-in
// path: the effective value of SettingEnabled is "false", the configuration
// sets no identity provider, and r counts no enabled stored provider. It
// returns an error that wraps ErrSignInPathUnavailable when r is nil or a
// read fails. A store calls it in the transaction of a write, after the
// write, so the check and the write commit together or not at all.
//
// A provider that is enabled counts, also when the server cannot reach it:
// the rule does not check network reach.
func (p SignInPath) Check(ctx context.Context, r SignInPathReader) error {
	if p.configured {
		return nil
	}

	if r == nil {
		return fmt.Errorf("%w: no reader", ErrSignInPathUnavailable)
	}

	value := p.static
	if !p.locked {
		stored, found, err := r.PasswordSignInStored(ctx)
		if err != nil {
			return fmt.Errorf("%w: read the setting %s: %w", ErrSignInPathUnavailable, SettingEnabled, err)
		}

		// A stored value that the declaration refuses is not read: the
		// setting then has its default, as the settings resource shows it.
		if !found || checkEnabled(stored) != nil {
			stored = ""
		}

		value = stored
	}

	return p.checkValue(ctx, value, r)
}

// StaticOff reports whether the static layer sets SettingEnabled to "false"
// and the configuration sets no identity provider. A start with such a
// configuration depends on the stored providers alone.
func (p SignInPath) StaticOff() bool {
	return p.locked && p.static == textFalse && !p.configured
}

// SettingGuard returns the guard that applies the rule to a change of the
// installation settings, in the transaction of the change. The guard reads
// the effective value after the change from the resource that the change
// gives, so the static layer and the database value both count. It reads the
// providers through the transaction, which must implement SignInPathReader:
// a transaction that does not fails closed with ErrSignInPathUnavailable.
func (p SignInPath) SettingGuard() SettingGuard {
	return SettingGuard{path: p}
}

// checkValue applies the rule to the effective value of SettingEnabled.
func (p SignInPath) checkValue(ctx context.Context, value string, r SignInPathReader) error {
	if p.configured || value != textFalse {
		return nil
	}

	if r == nil {
		return fmt.Errorf("%w: no reader", ErrSignInPathUnavailable)
	}

	n, err := r.CountEnabledSignInProviders(ctx)
	if err != nil {
		return fmt.Errorf("%w: count the sign-in providers: %w", ErrSignInPathUnavailable, err)
	}

	if n <= 0 {
		return ErrNoSignInPath
	}

	return nil
}

// SettingGuard is the setting.Guard of a SignInPath. Only
// SignInPath.SettingGuard makes one with a rule; the zero value applies the
// strictest rule.
type SettingGuard struct {
	path SignInPath
}

var _ setting.Guard = SettingGuard{path: SignInPath{static: "", configured: false, locked: false}}

// CheckChange implements setting.Guard.
func (g SettingGuard) CheckChange(
	ctx context.Context,
	tx setting.Tx,
	scope setting.Scope,
	after setting.Resource,
) error {
	if !scope.IsInstallation() {
		return nil
	}

	value, found := "", false

	for i := range after.Items {
		if after.Items[i].Key == SettingEnabled {
			value, found = after.Items[i].Value, true

			break
		}
	}

	// A registry with no declaration of the setting has no password sign-in
	// switch, so no change of the settings can turn the sign-in off.
	if !found {
		return nil
	}

	// Defense in depth: checkValue refuses a nil reader too. This check
	// stays so that a transaction of an adapter that does not read the
	// providers fails closed here, and does not rely on that check.
	r, ok := tx.(SignInPathReader)
	if !ok || r == nil {
		if g.path.configured || value != textFalse {
			return nil
		}

		return fmt.Errorf("%w: the settings transaction does not read the providers", ErrSignInPathUnavailable)
	}

	return g.path.checkValue(ctx, value, r)
}
