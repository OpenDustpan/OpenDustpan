package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// ipAllowlistSettings holds the IP allowlist store, the bootstrap exemption
// switch and the static lock of the switch.
type ipAllowlistSettings struct {
	store            ipallow.Store
	lock             *bool
	includeBootstrap bool
}

// defaultIPAllowlistSettings returns the IP allowlist settings before the
// options: no lock, the bootstrap admin token exempt and no store.
func defaultIPAllowlistSettings() *ipAllowlistSettings {
	return &ipAllowlistSettings{store: nil, lock: nil, includeBootstrap: false}
}

// WithIPAllowlists sets the static lock of the IP allowlist switch. A start
// without this call has no lock.
func WithIPAllowlists(on bool) Option {
	return func(o *settings) {
		v := on
		ipAllowlistConfig(o).lock = &v
	}
}

// WithIPAllowlistsIncludeBootstrap applies IP allowlists to the bootstrap
// admin token too when on is true. Off by default: the bootstrap admin token
// is exempt, so an administrator cannot lock themselves out.
func WithIPAllowlistsIncludeBootstrap(on bool) Option {
	return func(o *settings) { ipAllowlistConfig(o).includeBootstrap = on }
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
	on    bool
}

// Lookup implements setting.Static.
func (l ipAllowlistLockStatic) Lookup(key string) (setting.StaticValue, bool) {
	if key == ipallow.SettingEnabled {
		return setting.StaticValue{
			Source: setting.SourceFlag, Value: strconv.FormatBool(l.on), By: "WithIPAllowlists",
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
//
//nolint:ireturn // The settings service takes the port.
func ipAllowlistStatic(cfg *settings) setting.Static {
	if cfg.ipAllowlists == nil || cfg.ipAllowlists.lock == nil {
		return cfg.settingsConfig.static
	}

	return ipAllowlistLockStatic{inner: cfg.settingsConfig.static, on: *cfg.ipAllowlists.lock}
}

// ipAllowlistSwitchError returns the recorder of a failed switch read: one
// WARN line. The gate still denies (fail closed) when this runs.
func ipAllowlistSwitchError(cfg *settings) func(context.Context, error) {
	return func(ctx context.Context, err error) {
		if cfg == nil || cfg.logger == nil {
			return
		}

		cfg.logger.WarnContext(ctx, "read the IP allowlist switch", slog.String("error", err.Error()))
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
	gate, err := ipallow.NewGate(next, allow.store, enabled, allow.includeBootstrap, onSwitchError)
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
	gate, err := ipallow.NewGate(nil, allow.store, enabled, allow.includeBootstrap, onSwitchError)
	if err != nil {
		return denyAddressGate{err: err}
	}
	return gate
}

type denyAddressGate struct{ err error }

func (g denyAddressGate) CheckAddress(context.Context, namespace.Name) error { return g.err }
