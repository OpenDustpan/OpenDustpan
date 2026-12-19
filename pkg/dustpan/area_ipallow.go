package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// ipAllowlistSettings holds the IP allowlist store and the static lock of the switch.
type ipAllowlistSettings struct {
	store ipallow.Store
	lock  *bool
}

// defaultIPAllowlistSettings returns the IP allowlist settings before the
// options: no lock and no store.
func defaultIPAllowlistSettings() *ipAllowlistSettings {
	return &ipAllowlistSettings{store: nil, lock: nil}
}

// WithIPAllowlists sets the static lock of the IP allowlist switch. A start
// without this call has no lock.
func WithIPAllowlists(on bool) Option {
	return func(o *settings) {
		v := on
		ipAllowlistConfig(o).lock = &v
	}
}

// WithIPAllowlistStore sets the IP allowlist persistence port. Required when
// IP allowlists are on: every SQL adapter serves it from the same database
// connection as the other ports.
func WithIPAllowlistStore(s ipallow.Store) Option {
	return func(o *settings) { ipAllowlistConfig(o).store = s }
}

// ipAllowlistConfig returns the mutable allowlist settings of o, creating
// them when an Option runs on zero settings.
func ipAllowlistConfig(o *settings) *ipAllowlistSettings {
	if o.ipAllowlists == nil {
		o.ipAllowlists = defaultIPAllowlistSettings()
	}

	return o.ipAllowlists
}

// newIPAllowlistService builds the IP allowlist service from validated
// settings, or nil when no allowlist store is configured: an SDK user who
// did not pass WithIPAllowlistStore gets no allowlist routes.
func newIPAllowlistService(
	allow *ipAllowlistSettings,
	namespaces *namespace.Service,
	now func() time.Time,
	enabled func(context.Context) (bool, error),
) (*ipallow.Service, error) {
	if allow == nil || allow.store == nil {
		return nil, nil //nolint:nilnil // No allowlist store is a valid setup: the routes stay unmounted.
	}

	svc, err := ipallow.NewService(ipallow.Config{
		Store: allow.store, Namespaces: namespaces, Now: now, Enabled: enabled,
	})
	if err != nil {
		return nil, fmt.Errorf("ip allowlist service: %w", err)
	}

	return svc, nil
}

// ipAllowlistSwitch returns the switch that the gates and the service read:
// the setting ipAllowlist.enabled through the settings service, which applies
// the static layer, so a lock of the option --ip-allowlists applies too. A
// server with no settings store has the switch off. The settings service is
// built at the first read, when the options are final.
func ipAllowlistSwitch(cfg *settings) func(context.Context) (bool, error) {
	svc := sync.OnceValue(func() *setting.Service {
		return newSettingService(cfg, cfg.namespaceStore)
	})

	return func(ctx context.Context) (bool, error) {
		return listsEnabled(ctx, svc())
	}
}

// ipAllowlistLockStatic is the static layer with the lock that
// WithIPAllowlists sets for the switch of the IP allowlists. The lock wins
// over a value of the inner layer for the same key.
type ipAllowlistLockStatic struct {
	inner setting.Static
	lock  *bool
}

// Lookup implements setting.Static.
func (l ipAllowlistLockStatic) Lookup(key string) (setting.StaticValue, bool) {
	if key == ipallow.SettingEnabled && l.lock != nil {
		return setting.StaticValue{
			Source: setting.SourceFlag, Value: strconv.FormatBool(*l.lock), By: "WithIPAllowlists",
		}, true
	}

	if l.inner == nil {
		return setting.StaticValue{Source: "", Value: "", By: ""}, false
	}

	return l.inner.Lookup(key)
}

// ipAllowlistStatic returns the static layer of the settings service: the
// layer of WithSettings, with the lock of WithIPAllowlists when the option is
// set.
func ipAllowlistStatic(cfg *settings) ipAllowlistLockStatic {
	var lock *bool
	if cfg.ipAllowlists != nil {
		lock = cfg.ipAllowlists.lock
	}

	return ipAllowlistLockStatic{inner: cfg.settingsConfig.static, lock: lock}
}

// ipAllowlistSwitchError returns the recorder of a failed switch read: one
// WARN line and one audit entry in the installation scope. The gate still
// denies (fail closed) when this runs, also when the record fails.
func ipAllowlistSwitchError(cfg *settings) func(context.Context, error) {
	return func(ctx context.Context, err error) {
		if cfg == nil || cfg.logger == nil {
			return
		}

		cfg.logger.WarnContext(ctx, "read the IP allowlist switch", slog.String("error", err.Error()))

		server, ok := cfg.namespaceStore.(audit.ServerStore)
		if !ok || server == nil {
			return
		}

		if _, appendErr := server.AppendServer(ctx, ipAllowlistSwitchErrorEntry(time.Now())); appendErr != nil {
			cfg.logger.WarnContext(ctx, "record the IP allowlist switch read error",
				slog.String("error", appendErr.Error()))
		}
	}
}

// ipAllowlistSwitchErrorEntry returns the audit entry of a failed switch read:
// the gate denied the request because it could not tell if the lists are on.
func ipAllowlistSwitchErrorEntry(at time.Time) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       ipAllowlistLockSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionServerManageSettings),
		Object:        audit.ServerScope.String(),
		ObjectID:      "",
		Version:       "",
		ValuePath:     ipAllowlistLockPath,
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeFailure,
		RequestID:     "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "the IP allowlist switch could not be read, so the gate denied the request",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// denyAuthorizer denies every action with err. A missing switch must not
// produce a gate that silently allows.
type denyAuthorizer struct{ err error }

func (d denyAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return d.err
}

func (d denyAuthorizer) ListObjects(
	context.Context, identity.Principal, identity.Action,
) (identity.Scope, error) {
	return identity.Scope{}, d.err
}

// allowlistGate wraps next in the IP allowlist gate. The gate is always built;
// it reads the switch on each call.
//
//nolint:ireturn // The adapters take the port.
func allowlistGate(
	next identity.Authorizer,
	allow *ipAllowlistSettings,
	enabled func(context.Context) (bool, error),
	onSwitchError func(context.Context, error),
) identity.Authorizer {
	if allow == nil || allow.store == nil {
		return next
	}
	gate, err := ipallow.NewGate(next, allow.store, enabled, onSwitchError)
	if err != nil {
		// Defense in depth: a missing switch must not produce a gate that silently allows.
		return denyAuthorizer{err: err}
	}
	return gate
}

// allowlistAddressGate returns the address-only gate for the capability routes
// of the tool adapters. It is always built when a store exists.
//
//nolint:ireturn // The adapters take the port.
func allowlistAddressGate(
	allow *ipAllowlistSettings,
	enabled func(context.Context) (bool, error),
	onSwitchError func(context.Context, error),
) interface {
	CheckAddress(ctx context.Context, ns namespace.Name) error
} {
	if allow == nil || allow.store == nil {
		return nil
	}
	gate, err := ipallow.NewGate(nil, allow.store, enabled, onSwitchError)
	if err != nil {
		// Defense in depth: NewGate refuses a nil switch. This branch stays so that
		// a missing switch never produces a gate that skips the address check,
		// whatever the callers pass.
		return denyAddressGate{err: err}
	}
	return gate
}

// routeAddressGate returns the address-only gate for the tool-neutral
// adapters: the shared route wrapper and the adapter address checks run it
// before the lookup of the object, with no policy.
func routeAddressGate(cfg *settings) adapterAddressGate {
	return adapterAddressGate{
		gate: allowlistAddressGate(cfg.ipAllowlists, ipAllowlistSwitch(cfg), ipAllowlistSwitchError(cfg)),
	}
}

// adapterAddressGate is the address-only gate of the tool-neutral adapters.
// A server with no store of IP allowlists has no gate: then no namespace has
// a list, and CheckAddress allows every address, as the authorizer does.
type adapterAddressGate struct {
	gate interface {
		CheckAddress(ctx context.Context, ns namespace.Name) error
	}
}

// CheckAddress checks the client address in ctx against the IP allowlist of
// the namespace ns.
func (g adapterAddressGate) CheckAddress(ctx context.Context, ns namespace.Name) error {
	if g.gate == nil {
		return nil
	}

	if err := g.gate.CheckAddress(ctx, ns); err != nil {
		return fmt.Errorf("check the ip allowlist: %w", err)
	}

	return nil
}

// denyAddressGate refuses every address check with err.
type denyAddressGate struct{ err error }

func (g denyAddressGate) CheckAddress(context.Context, namespace.Name) error { return g.err }
