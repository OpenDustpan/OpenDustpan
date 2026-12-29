package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// signInPathValuePath is the value path of the audit entry of a start that
// the rule of a sign-in path refused.
const signInPathValuePath = "/sign-in/local-password/enabled"

// errSignInPathStart refuses a start: the static layer sets the password
// sign-in to "false", the configuration sets no identity provider, and the
// store holds no enabled identity provider. Nobody could sign in to the
// console.
var errSignInPathStart = errors.New(
	"the static layer sets " + localuser.SettingEnabled + " to \"false\" and the installation has no identity " +
		"provider, so nobody could sign in: add an identity provider to the configuration, or delete the static " +
		"value of " + localuser.SettingEnabled + ", then start the server again",
)

// signInPathOf returns the rule of a sign-in path for the configuration of
// cfg: the identity providers of the configuration, and the value of the
// password sign-in setting in the static layer.
func signInPathOf(cfg *settings) signinpath.Rule {
	configured := len(cfg.oidcProviders) > 0 || len(cfg.ldapProviders) > 0

	static, ok := staticSignInValue(cfg)
	if !ok {
		return signinpath.New(configured, nil)
	}

	return signinpath.New(configured, &static.Value)
}

// signInFactsSetter is a store that counts the site administrators that can sign
// in. It needs the values of the configuration that the database does not hold.
type signInFactsSetter interface {
	SetSignInFacts(facts signinpath.Facts)
}

// setSignInFacts gives the store of cfg the identity providers of the
// configuration and the static value of the password sign-in setting.
func setSignInFacts(cfg *settings) {
	s, ok := cfg.namespaceStore.(signInFactsSetter)
	if !ok {
		cfg.logger.Warn("the store does not take the identity providers of the configuration, so its count of the " +
			"site administrators that can sign in can be wrong: add the method SetSignInFacts to the store")

		return
	}

	ids := make([]string, 0, len(cfg.oidcProviders)+len(cfg.ldapProviders))

	for i := range cfg.oidcProviders {
		ids = append(ids, cfg.oidcProviders[i].ID)
	}

	for i := range cfg.ldapProviders {
		ids = append(ids, cfg.ldapProviders[i].ID)
	}

	static, found := staticSignInValue(cfg)
	if !found {
		s.SetSignInFacts(signinpath.NewFacts(ids, nil))

		return
	}

	s.SetSignInFacts(signinpath.NewFacts(ids, &static.Value))
}

// staticSignInValue returns the value of the password sign-in setting in the
// static layer of cfg, and whether the static layer sets it.
func staticSignInValue(cfg *settings) (setting.StaticValue, bool) {
	if cfg.settingsConfig.static == nil {
		return setting.StaticValue{Source: "", Value: "", By: ""}, false
	}

	return cfg.settingsConfig.static.Lookup(localuser.SettingEnabled)
}

// signInPathStart is what the start needs to check the rule of a sign-in
// path.
type signInPathStart struct {
	path signinpath.Rule
	// static is the value of the static layer: By names the flag, the
	// variable or the file key that sets it.
	static setting.StaticValue
	// reader reads the stored providers and the stored value. It is nil when
	// the store does not keep the sign-in providers.
	reader signinpath.Reader
	// audit is the audit store of the installation scope, or nil.
	audit audit.ServerStore
	// api is true when the process runs the api component. Only that
	// component serves the console sign-in and reads the identity providers
	// of the configuration, so only its start checks the rule.
	api bool
}

// newSignInPathStart returns the start check of the rule of a sign-in path
// of cfg.
func newSignInPathStart(cfg *settings) signInPathStart {
	server, ok := cfg.namespaceStore.(audit.ServerStore)
	if !ok {
		server = nil
	}

	var reader signinpath.Reader

	if providers, stored := cfg.namespaceStore.(session.ProviderConfigStore); stored {
		reader = startSignInReader{providers: providers, settings: cfg.settingsConfig.store}
	}

	static, _ := staticSignInValue(cfg)

	return signInPathStart{
		path: signInPathOf(cfg), static: static, reader: reader, audit: server,
		api: cfg.components.Has(ComponentAPI),
	}
}

// refuseSignInLockout refuses the start when the static layer sets the
// password sign-in to "false", the configuration sets no identity provider,
// and the store holds no enabled identity provider. A start with that state
// would leave nobody able to sign in to the console. It fails closed: when it
// cannot read the providers, it refuses the start. The refusal is recorded as
// far as the server can, and it never depends on the record.
//
// Defense in depth: each change of the settings and of the providers applies
// the same rule in its transaction, and the restore applies it in the swap.
// This check stays so that a change of the configuration cannot start the
// server in that state. It does not rely on those checks.
func (s *Server) refuseSignInLockout(ctx context.Context) error {
	// A process with no api component serves no sign-in and reads no
	// identity provider of the configuration.
	if !s.signInPath.api || !s.signInPath.path.StaticOff() {
		return nil
	}

	err := s.signInPath.path.Check(ctx, s.signInPath.reader)
	if err == nil {
		return nil
	}

	static := s.signInPath.static

	// Fail closed: any error that is not the refusal of the rule also stops
	// the start, with a denied entry.
	if !errors.Is(err, localuser.ErrNoSignInPath) {
		s.recordSignInPathStart(ctx, signInPathStartEntry(static, s.now(),
			"the start was refused: the static layer ("+static.By+") sets "+localuser.SettingEnabled+
				" to \"false\" and the server cannot read the identity providers"))

		return fmt.Errorf("check the sign-in path at the start: %w: make sure that the store is available, "+
			"then start the server again", err)
	}

	s.logger.WarnContext(ctx, "password sign-in: off with no identity provider",
		slog.String("set_by", static.By))

	s.recordSignInPathStart(ctx, signInPathStartEntry(static, s.now(),
		"the start was refused: the static layer ("+static.By+") sets "+localuser.SettingEnabled+
			" to \"false\" and the installation has no identity provider"))

	return errSignInPathStart
}

// recordSignInPathStart appends entry, the denied entry of a refused start,
// when the server has an audit store. The refusal never depends on the
// record: a failed append is logged.
func (s *Server) recordSignInPathStart(ctx context.Context, entry audit.Entry) {
	if s.signInPath.audit == nil {
		return
	}

	if _, appendErr := s.signInPath.audit.AppendServer(ctx, entry); appendErr != nil {
		s.logger.WarnContext(ctx, "record the refused start", slog.String("error", appendErr.Error()))
	}
}

// signInPathStartEntry returns the audit entry of a start that the rule of a
// sign-in path refused, with reason as its reason.
func signInPathStartEntry(static setting.StaticValue, at time.Time, reason string) audit.Entry {
	return audit.Entry{
		At:         at.UTC(),
		Namespace:  audit.ServerScope,
		Subject:    ipAllowlistLockSubject,
		IDPSubject: "",
		TokenID:    "",
		Action:     string(identity.ActionServerManageSettings),
		Object:     audit.ServerScope.String(),
		ObjectID:   "",
		Version:    "",
		ValuePath:  signInPathValuePath,
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: localuser.SettingEnabled, Old: nil, New: "false", Layer: string(static.Source), TakesEffect: ""},
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        reason,
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// startSignInReader is signinpath.Reader over the stores of the
// start. The start reads outside a write transaction: it writes nothing.
type startSignInReader struct {
	providers session.ProviderConfigStore
	settings  setting.Store
}

// PasswordSignInStored implements signinpath.Reader.
func (r startSignInReader) PasswordSignInStored(ctx context.Context) (string, bool, error) {
	if r.settings == nil {
		return "", false, nil
	}

	stored, err := r.settings.Load(ctx, setting.InstallationScope())
	if err != nil {
		return "", false, fmt.Errorf("read the installation settings: %w", err)
	}

	value, ok := stored.Values[localuser.SettingEnabled]

	return value, ok, nil
}

// CountEnabledSignInProviders implements signinpath.Reader.
func (r startSignInReader) CountEnabledSignInProviders(ctx context.Context) (int64, error) {
	list, err := r.providers.ListProviderConfigs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list the sign-in providers: %w", err)
	}

	var n int64

	for i := range list {
		if list[i].CanSignIn() {
			n++
		}
	}

	return n, nil
}
