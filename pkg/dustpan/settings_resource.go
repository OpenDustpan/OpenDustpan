package dustpan

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const sinkLagKey = "audit-sink-max-lag-seconds"

func sinkLagDeclaration() setting.Declaration {
	return setting.Declaration{
		Key: sinkLagKey, Level: setting.LevelInstallation, Kind: setting.KindInt,
		Default: strconv.Itoa(serverapi.AuditSinkMaxLagSeconds),
		Secret:  false, Database: false, StaticCredentialHost: false, Apply: setting.ApplyRestart, Check: nil,
		ReducesSecurity: nil, Limit: 0,
		Doc: "The maximum age in seconds of the oldest pending audit entry before GET /health/ready answers 503.",
	}
}

// drainPeriodKey is the key of the drain period in the settings resource.
const drainPeriodKey = "server.drainPeriod"

// drainPeriodDeclaration returns the declaration of the drain period: the
// time between the stop signal and the start of the shutdown. The value is
// the drain that WithDrainPeriod set. The setting is read only: no database
// layer holds it, and no flag, variable or file key sets it.
func drainPeriodDeclaration(period time.Duration) setting.Declaration {
	return setting.Declaration{
		Key: drainPeriodKey, Level: setting.LevelInstallation, Kind: setting.KindString, Default: period.String(),
		Secret: false, Database: false, StaticCredentialHost: false, Apply: setting.ApplyRestart, Check: nil,
		ReducesSecurity: nil,
		Doc: "The time between the stop signal and the start of the shutdown. In it, GET /health/ready " +
			"answers 503 and the server serves all other requests, so a load balancer takes the instance " +
			"out of its pool.",
		Limit: 0,
	}
}

// readOnlyDeclaration returns the declaration of a value that the server sets
// itself: no database layer holds it.
func readOnlyDeclaration(key string, kind setting.Kind, value, doc string) setting.Declaration {
	return setting.Declaration{
		Key: key, Level: setting.LevelInstallation, Kind: kind, Default: value,
		Secret: false, Database: false, StaticCredentialHost: false, Apply: setting.ApplyRestart, Check: nil,
		ReducesSecurity: nil, Doc: doc, Limit: 0,
	}
}

// The keys of the times of the signed download URL of a Pulumi plugin.
const (
	pluginURLValidityKey  = "registry.pluginURLValiditySeconds"
	pluginURLClockSkewKey = "registry.pluginURLClockSkewSeconds"
)

// pluginURLDeclarations returns the times of the signed download URL of a
// Pulumi plugin, as read-only settings: each one shows the value that the
// signer uses.
func pluginURLDeclarations() []setting.Declaration {
	return []setting.Declaration{
		readOnlyDeclaration(pluginURLValidityKey, setting.KindInt, strconv.Itoa(int(pluginurl.Validity.Seconds())),
			"The seconds that a signed download URL of a Pulumi plugin is valid after its issue."),
		readOnlyDeclaration(
			pluginURLClockSkewKey,
			setting.KindInt,
			strconv.Itoa(int(pluginurl.ClockSkew.Seconds())),
			"The seconds that the expiry of a signed download URL of a Pulumi plugin can be further in the future than "+
				"its validity: the difference between the clocks of two servers that a download accepts.",
		),
	}
}

// The keys of the bounds of the read of a written state for the state facts
// of the gates.
const (
	stateFactsMaxBytesKey           = "gates.stateFacts.maxBytes"
	stateFactsMaxCheckpointBytesKey = "gates.stateFacts.maxCheckpointBytes"
	stateFactsMaxDepthKey           = "gates.stateFacts.maxDepth"
	stateFactsMaxInstancesKey       = "gates.stateFacts.maxInstances"
	stateFactsMaxRemovedKey         = "gates.stateFacts.maxRemoved"
	stateFactsMaxRemovedBytesKey    = "gates.stateFacts.maxRemovedBytes"
	stateFactsReadTimeoutKey        = "gates.stateFacts.readTimeout"
)

// stateFactsDeclarations returns the bounds of the read of a written state
// for the state facts of the gates, as read-only settings: each one shows the
// value that the server runs with. maxStateBytes is the bound of one state
// version that the server got, and maxCheckpointBytes the bound of one
// checkpoint. Each is 0 for the default.
func stateFactsDeclarations(maxStateBytes int64, maxCheckpointBytes int) []setting.Declaration {
	if maxCheckpointBytes <= 0 {
		maxCheckpointBytes = stack.DefaultMaxCheckpointBytes
	}

	if maxStateBytes <= 0 {
		maxStateBytes = workspace.DefaultMaxStateBytes
	}

	return []setting.Declaration{
		readOnlyDeclaration(stateFactsMaxBytesKey, setting.KindInt, strconv.FormatInt(maxStateBytes, 10),
			"The largest OpenTofu state, in bytes, that the server reads to give the gates the state facts of a "+
				"write. It is the bound of one state version. A larger state is refused."),
		readOnlyDeclaration(stateFactsMaxCheckpointBytesKey, setting.KindInt, strconv.Itoa(maxCheckpointBytes),
			"The largest Pulumi state, in bytes, that the server reads to give the gates the state facts of a "+
				"write. It is the bound of one checkpoint. A larger state is refused."),
		readOnlyDeclaration(stateFactsMaxDepthKey, setting.KindInt, strconv.Itoa(workspace.MaxStateDepth),
			"The deepest nesting of a written state that the server reads for the state facts. A deeper "+
				"state is refused."),
		readOnlyDeclaration(stateFactsMaxInstancesKey, setting.KindInt, strconv.Itoa(workspace.MaxRollbackInstances),
			"The most resource instances of an OpenTofu state, or resources of a Pulumi state, that the "+
				"server counts for the state facts. A state "+
				"with more is refused."),
		readOnlyDeclaration(stateFactsMaxRemovedKey, setting.KindInt, strconv.Itoa(gate.MaxRemovedAddresses),
			"The most addresses or URNs that `state.removed` can hold for one write. A write above it is refused."),
		readOnlyDeclaration(stateFactsMaxRemovedBytesKey, setting.KindInt, strconv.Itoa(gate.MaxRemovedBytes),
			"The largest total size, in bytes, of the addresses or URNs in `state.removed` for one write. "+
				"A write above it is refused."),
		readOnlyDeclaration(stateFactsReadTimeoutKey, setting.KindString, stategate.StateReadTimeout.String(),
			"The longest time that the server reads the body of a written state for the state facts."),
	}
}

// errRetentionRange is the reason of a refused retention value.
var errRetentionRange = fmt.Errorf("give 0 (keep forever) or a whole number of hours from %d to %d",
	gate.MinRetentionHours, gate.MaxRetentionHours)

// retentionCheck runs the check of the gate package and gives the settings
// resource a reason that holds no package prefix and does not repeat the key:
// the answer names the key itself.
func retentionCheck(value string) error {
	if gate.RetentionCheck(value) != nil {
		return errRetentionRange
	}

	return nil
}

// decisionRecordRetentionDeclaration returns the declaration of the retention
// period of the decision records, in whole hours. The default "0" keeps the
// records forever. The setting prunes decision records only and never an audit
// entry. A server with a durable store prunes the records about once an hour.
// A change to a shorter period, or from keep-forever to a period, needs a
// fresh authentication, because it deletes evidence sooner.
func decisionRecordRetentionDeclaration() setting.Declaration {
	return setting.Declaration{
		Key: gate.RetentionKey, Level: setting.LevelInstallation, Kind: setting.KindInt, Default: "0",
		Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
		// The kind check of the setting package and RetentionCheck both run, so
		// the declaration does not rely on one of them alone.
		Check:           retentionCheck,
		ReducesSecurity: gate.RetentionReducesSecurity,
		Doc: fmt.Sprintf("The hours that the server keeps decision records, from %d to %d. 0 keeps decision "+
			"records forever. The setting never deletes an audit entry. A server with a durable store deletes "+
			"the expired decision records about once an hour.", gate.MinRetentionHours, gate.MaxRetentionHours),
		Limit: 0,
	}
}

// supersededGraceDeclaration declares the grace period of superseded
// checkpoint blobs for the settings resource of the installation. The
// database layer holds it, and the sweep reads it at each run. A shorter
// period is weaker.
func supersededGraceDeclaration() setting.Declaration {
	return setting.Declaration{
		Key: stack.SettingSupersededGraceMinutes, Level: setting.LevelInstallation, Kind: setting.KindInt,
		Default: strconv.Itoa(stack.DefaultSupersededGraceMinutes), Secret: false, Database: true,
		StaticCredentialHost: false, Apply: setting.ApplyLive,
		Check: func(value string) error {
			_, err := stack.ParseSupersededGrace(value)

			return err
		},
		ReducesSecurity: stack.SupersededGraceReducesSecurity,
		Doc: fmt.Sprintf("The minutes that a checkpoint blob that a later save replaced stays before the "+
			"sweep deletes it: %d to %d. The sweep reads the value at each run, about every 15 minutes.",
			stack.MinSupersededGraceMinutes, stack.MaxSupersededGraceMinutes),
		Limit: 0,
	}
}

// triggerLimitDeclaration uses the same bounds as the trigger write.
func triggerLimitDeclaration(key string, fallback int, doc string) setting.Declaration {
	return setting.Declaration{
		Key: key, Level: setting.LevelInstallation, Kind: setting.KindInt, Default: strconv.Itoa(fallback),
		Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive,
		Check: func(value string) error {
			_, err := triggerlimit.Parse(value)
			return err
		},
		ReducesSecurity: nil, Doc: doc, Limit: 0,
	}
}

// settingDeclarations returns the declarations of the settings resource: the
// declarations of WithSettings and the settings that the server declares
// itself.
func settingDeclarations(cfg *settings) []setting.Declaration {
	allowlist := ipallow.SettingDeclarations()

	out := make([]setting.Declaration, 0, len(cfg.settingsConfig.declarations)+len(allowlist))
	out = append(out, cfg.settingsConfig.declarations...)

	// The declarations that the caller gave may hold the allowlist settings
	// already (the command does). A key that two declarations share is an error,
	// so a declaration of the allowlist that the caller gave is not added again.
	given := make(map[string]bool, len(out))
	for i := range out {
		given[out[i].Key] = true
	}

	for i := range allowlist {
		if !given[allowlist[i].Key] {
			out = append(out, allowlist[i])
		}
	}

	// The command gives these declarations too. The server always uses its own
	// ones, so that a declaration of the caller cannot change the default or the
	// security rule of a key.
	own := append(mfa.SettingDeclarations(), setting.FreshAuthEnabledDeclaration())
	for i := range own {
		if cfg.mfaLockoutAllowed && own[i].Key == mfa.SettingRequireForAll {
			own[i].Check = nil
		}

		out = slices.DeleteFunc(out, func(d setting.Declaration) bool {
			return d.Key == own[i].Key && d.Level == own[i].Level
		})
	}

	out = append(out, own...)

	out = append(out, ipAllowlistNamespaceDeclarations()...)

	if len(cfg.auditSinks) > 0 {
		out = append(out, sinkLagDeclaration())
	}

	out = append(out, stateFactsDeclarations(cfg.maxStateBytes, cfg.maxCheckpointBytes)...)
	out = append(out, pluginURLDeclarations()...)

	out = append(
		out,
		supersededGraceDeclaration(),
		itemKeyOrphanGraceDeclaration(),
		decisionRecordRetentionDeclaration(),
		drainPeriodDeclaration(cfg.drainPeriod),
		triggerLimitDeclaration(triggerlimit.UnitKey, triggerlimit.UnitDefault,
			"The maximum number of triggers on one unit. A lower limit keeps existing triggers."),
		triggerLimitDeclaration(triggerlimit.SourceKey, triggerlimit.SourceDefault,
			"The maximum number of followers of one source unit. A lower limit keeps existing followers."),
	)
	out = append(out, lockwatchsvc.SettingDeclarations()...)

	return out
}

// settingsConfig holds what WithSettings sets.
type settingsConfig struct {
	store        setting.Store
	declarations []setting.Declaration
	static       setting.Static
}

// WithSettings sets the store, the declarations and the static layer of the
// settings resource. With a store, the server serves
// GET and PATCH on /api/dustpan/v1/settings and on
// /api/dustpan/v1/namespaces/{namespace}/settings. Without one, the routes
// answer 501.
//
// The static layer holds the values that a flag, an environment variable or
// the configuration file give. It wins over the database layer and locks the
// setting. The trigger limits and full sync accept only database values. NewServer
// refuses a static value for each of them. Nil means no static value. A declaration
// that is not valid, or a key that two declarations share, makes NewServer fail.
func WithSettings(store setting.Store, declarations []setting.Declaration, static setting.Static) Option {
	return func(o *settings) {
		o.settingsConfig = settingsConfig{store: store, declarations: declarations, static: static}
	}
}

// checkSettingDeclarations refuses declarations that are not valid.
func checkSettingDeclarations(cfg *settings) error {
	if cfg.settingsConfig.store == nil {
		return nil
	}

	// A trigger save reads its limits, and a group sync reads full sync, in the
	// write transaction. A static override would let the API show a value that
	// the store cannot see.
	if static := cfg.settingsConfig.static; static != nil {
		for _, key := range []string{triggerlimit.UnitKey, triggerlimit.SourceKey, principal.SettingFullSync} {
			if _, ok := static.Lookup(key); ok {
				return fmt.Errorf("%w: set %s through the installation settings API only", ErrInvalidOption, key)
			}
		}
	}

	if err := checkStaticRequireForAll(cfg); err != nil {
		return err
	}

	if static := cfg.settingsConfig.static; static != nil && len(cfg.auditSinks) > 0 {
		if _, set := static.Lookup(sinkLagKey); set {
			return fmt.Errorf("%s is read only: %w", sinkLagKey, ErrInvalidOption)
		}
	}

	if _, err := setting.NewRegistry(settingDeclarations(cfg)); err != nil {
		return fmt.Errorf("settings: %w", err)
	}

	return nil
}

// checkStaticRequireForAll refuses a static value of mfa.requireForAll that the
// declaration refuses. The settings resource does not check a static value, and
// this one would lock out each person with no factor.
func checkStaticRequireForAll(cfg *settings) error {
	static := cfg.settingsConfig.static
	if static == nil || cfg.mfaLockoutAllowed {
		return nil
	}

	v, set := static.Lookup(mfa.SettingRequireForAll)
	if !set {
		return nil
	}

	decls := mfa.SettingDeclarations()

	for i := range decls {
		if decls[i].Key != mfa.SettingRequireForAll {
			continue
		}

		if err := decls[i].CheckValue(v.Value); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
	}

	return nil
}

// newSettingService builds the settings service from what WithSettings set,
// or returns nil when it set no store. A nil service makes the routes answer
// 501. checkSettingDeclarations has checked the declarations already.
func newSettingService(cfg *settings, namespaces setting.Namespaces) *setting.Service {
	if cfg.settingsConfig.store == nil {
		return nil
	}

	registry, err := setting.NewRegistry(settingDeclarations(cfg))
	if err != nil {
		// Defense in depth: NewServer checks the declarations before it builds
		// the service. A set of declarations that fails here gives no service,
		// so the routes answer 501 and never serve a registry that is not valid.
		return nil
	}

	// Each change of the settings applies the rule of a sign-in path in its
	// transaction, so a change and a concurrent disable or delete of the last
	// identity provider cannot both pass.
	return setting.NewService(cfg.settingsConfig.store, registry, ipAllowlistStatic(cfg), namespaces, cfg.now).
		WithGuards(signInPathOf(cfg), mfaLockoutGuard{allowed: cfg.mfaLockoutAllowed})
}

// restoreAccessSettingStaticReader returns the reader that says whether the
// static layer sets the restore access setting, or nil when the server keeps
// no settings.
func restoreAccessSettingStaticReader(cfg *settings) func(context.Context) (bool, error) {
	svc := newSettingService(cfg, nil)
	if svc == nil {
		return nil
	}

	return func(ctx context.Context) (bool, error) {
		item, err := svc.Effective(ctx, setting.InstallationScope(), backup.SettingRestoreAccessTables)
		if err != nil {
			return false, fmt.Errorf("read the restore access setting: %w", err)
		}

		return item.Source != setting.SourceDatabase && item.Source != setting.SourceDefault, nil
	}
}

// restoreAccessSettingReader returns the reader of the stored text of the
// restore access setting, or nil when the server keeps no settings. A key that
// the declarations do not hold makes the reader fail, and the restore then
// keeps the access tables.
func restoreAccessSettingReader(cfg *settings) func(context.Context) (string, error) {
	svc := newSettingService(cfg, nil)
	if svc == nil {
		return nil
	}

	return func(ctx context.Context) (string, error) {
		item, err := svc.Effective(ctx, setting.InstallationScope(), backup.SettingRestoreAccessTables)
		if err != nil {
			return "", fmt.Errorf("read the restore access setting: %w", err)
		}

		return item.Value, nil
	}
}

// supersededGraceOf returns the reader of the setting
// stack.supersededGraceMinutes from the settings service: the effective
// value, read at each run of the sweep. With no settings service the default
// applies, as the settings API shows it.
func supersededGraceOf(svc *setting.Service) func(context.Context) (time.Duration, error) {
	return func(ctx context.Context) (time.Duration, error) {
		if svc == nil {
			return time.Duration(stack.DefaultSupersededGraceMinutes) * time.Minute, nil
		}

		item, err := svc.Effective(ctx, setting.InstallationScope(), stack.SettingSupersededGraceMinutes)
		if err != nil {
			return 0, fmt.Errorf("read the setting %s: %w", stack.SettingSupersededGraceMinutes, err)
		}

		return stack.ParseSupersededGrace(item.Value)
	}
}
