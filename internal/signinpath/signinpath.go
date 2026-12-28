// Package signinpath holds the rule of a sign-in path: no write leaves the
// password sign-in of local users at "false" while the installation has no
// identity provider. Each write that can break the rule applies it in its
// own database transaction: a change of the installation settings, an
// update that disables, a disable or a delete of a stored identity provider,
// and the swap of a restore. The start applies it to a static value.
package signinpath

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/setting"
)

// valueOff is the value of localuser.SettingEnabled that turns the password
// sign-in off.
const valueOff = "false"

// errReadOnly refuses a write through the transaction that CheckWrite gives
// to a guard. A guard only reads.
var errReadOnly = errors.New("the transaction of a sign-in path check only reads")

// Reader reads, in the transaction of a write, what the rule needs. A store
// implements it on the queries of its transaction, so the rule reads the
// rows that the write commits with.
type Reader interface {
	// PasswordSignInStored returns the database value of
	// localuser.SettingEnabled of the installation. found is false when the
	// database holds no value.
	PasswordSignInStored(ctx context.Context) (value string, found bool, err error)
	// CountEnabledSignInProviders returns the count of the stored sign-in
	// providers that can sign a person in: enabled and not damaged.
	CountEnabledSignInProviders(ctx context.Context) (int64, error)
}

// Rule is the rule for one configuration of the server: whether the
// configuration sets an identity provider, and the value of
// localuser.SettingEnabled in the static layer. It is a setting.Guard.
//
// The zero value is the strictest rule: no identity provider of the
// configuration and no static value. It never allows a change that a value
// of New refuses.
type Rule struct {
	static     string
	configured bool
	locked     bool
}

var _ setting.Guard = Rule{static: "", configured: false, locked: false}

// New returns the rule for a configuration. configured is true when the
// configuration sets an identity provider (an OIDC provider or an LDAP
// provider). static is the value of localuser.SettingEnabled in the static
// layer, or nil when the static layer does not set it.
func New(configured bool, static *string) Rule {
	r := Rule{static: "", configured: configured, locked: false}

	if static != nil {
		r.static, r.locked = *static, true
	}

	return r
}

// Check returns localuser.ErrNoSignInPath when the rows that rd reads leave
// no sign-in path: the effective value of localuser.SettingEnabled is
// "false", the configuration sets no identity provider, and rd counts no
// enabled stored provider. It returns an error that wraps
// localuser.ErrSignInPathUnavailable when rd is nil or a read fails.
//
// A provider that is enabled counts, also when the server cannot reach it:
// the rule does not check network reach.
func (r Rule) Check(ctx context.Context, rd Reader) error {
	if r.configured {
		return nil
	}

	if rd == nil {
		return fmt.Errorf("%w: no reader", localuser.ErrSignInPathUnavailable)
	}

	value := r.static
	if !r.locked {
		stored, found, err := rd.PasswordSignInStored(ctx)
		if err != nil {
			return fmt.Errorf("%w: read the setting %s: %w",
				localuser.ErrSignInPathUnavailable, localuser.SettingEnabled, err)
		}

		// A stored value that the declaration refuses is not read: the
		// setting then has its default, as the settings resource shows it.
		if !found || !knownValue(stored) {
			stored = ""
		}

		value = stored
	}

	return r.checkValue(ctx, value, rd)
}

// StaticOff reports whether the static layer sets localuser.SettingEnabled
// to "false" and the configuration sets no identity provider. A start with
// such a configuration depends on the stored providers alone.
func (r Rule) StaticOff() bool {
	return r.locked && r.static == valueOff && !r.configured
}

// CheckChange implements setting.Guard. For a change of the installation
// settings, after holds the effective value of localuser.SettingEnabled after
// the change, with the static layer applied. A resource with no item of the
// setting (a provider write or a restore gives none) makes the rule read the
// stored value. The rule reads the providers through tx, which must
// implement Reader: a tx that does not fails closed with
// localuser.ErrSignInPathUnavailable.
func (r Rule) CheckChange(ctx context.Context, tx setting.Tx, scope setting.Scope, after setting.Resource) error {
	if !scope.IsInstallation() || r.configured {
		return nil
	}

	value, found := itemValue(after)

	// Defense in depth: checkValue and Check refuse a nil reader too. This
	// check stays so that a transaction of an adapter that does not read the
	// providers fails closed here, and does not rely on those checks.
	rd, ok := tx.(Reader)
	if !ok || rd == nil {
		if found && value != valueOff {
			return nil
		}

		return fmt.Errorf("%w: the transaction does not read the providers", localuser.ErrSignInPathUnavailable)
	}

	if !found {
		return r.Check(ctx, rd)
	}

	return r.checkValue(ctx, value, rd)
}

// checkValue applies the rule to the effective value of
// localuser.SettingEnabled.
func (r Rule) checkValue(ctx context.Context, value string, rd Reader) error {
	if r.configured || value != valueOff {
		return nil
	}

	if rd == nil {
		return fmt.Errorf("%w: no reader", localuser.ErrSignInPathUnavailable)
	}

	n, err := rd.CountEnabledSignInProviders(ctx)
	if err != nil {
		return fmt.Errorf("%w: count the sign-in providers: %w", localuser.ErrSignInPathUnavailable, err)
	}

	if n <= 0 {
		return localuser.ErrNoSignInPath
	}

	return nil
}

// CheckWrite applies guard to the rows that rd reads, in the transaction of
// a write that does not change the settings: a provider write or the swap of
// a restore. A nil guard applies the strictest rule (fail closed).
func CheckWrite(ctx context.Context, guard setting.Guard, rd Reader) error {
	if guard == nil {
		guard = Rule{static: "", configured: false, locked: false}
	}

	none := setting.Resource{Items: nil, Revision: 0}

	if err := guard.CheckChange(ctx, readerTx{rd: rd}, setting.InstallationScope(), none); err != nil {
		return fmt.Errorf("check the sign-in path: %w", err)
	}

	return nil
}

// itemValue returns the value of localuser.SettingEnabled in res, and whether
// res holds it.
func itemValue(res setting.Resource) (string, bool) {
	for i := range res.Items {
		if res.Items[i].Key == localuser.SettingEnabled {
			return res.Items[i].Value, true
		}
	}

	return "", false
}

// knownValue reports whether value is a value that the declaration of
// localuser.SettingEnabled accepts.
func knownValue(value string) bool {
	return value == "" || value == "true" || value == valueOff
}

// readerTx is the setting.Tx that CheckWrite gives to a guard: it reads
// through rd and refuses each write.
type readerTx struct {
	rd Reader
}

// Load implements setting.Tx. A guard reads through the Reader.
func (readerTx) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return setting.Stored{Values: nil, Revision: 0, Digest: ""}, errReadOnly
}

// Put implements setting.Tx.
func (readerTx) Put(context.Context, setting.Scope, string, string, int64) error { return errReadOnly }

// Remove implements setting.Tx.
func (readerTx) Remove(context.Context, setting.Scope, string) error { return errReadOnly }

// SetRevision implements setting.Tx.
func (readerTx) SetRevision(context.Context, setting.Scope, int64) error { return errReadOnly }

// SetDigest implements setting.Tx.
func (readerTx) SetDigest(context.Context, string, int64) error { return errReadOnly }

// Append implements setting.Tx.
func (readerTx) Append(context.Context, audit.Entry) error { return errReadOnly }

// PasswordSignInStored implements Reader.
func (t readerTx) PasswordSignInStored(ctx context.Context) (string, bool, error) {
	if t.rd == nil {
		return "", false, fmt.Errorf("%w: no reader", localuser.ErrSignInPathUnavailable)
	}

	value, found, err := t.rd.PasswordSignInStored(ctx)
	if err != nil {
		return "", false, fmt.Errorf("read the stored setting: %w", err)
	}

	return value, found, nil
}

// CountEnabledSignInProviders implements Reader.
func (t readerTx) CountEnabledSignInProviders(ctx context.Context) (int64, error) {
	if t.rd == nil {
		return 0, fmt.Errorf("%w: no reader", localuser.ErrSignInPathUnavailable)
	}

	n, err := t.rd.CountEnabledSignInProviders(ctx)
	if err != nil {
		return 0, fmt.Errorf("count the providers: %w", err)
	}

	return n, nil
}
