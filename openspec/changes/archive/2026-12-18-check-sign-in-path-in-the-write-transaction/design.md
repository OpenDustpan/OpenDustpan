## Structure

The rule has one source: `localuser.SignInPath`. Its fields are unexported,
and only `NewSignInPath` sets them. The zero value is the strictest rule (no
identity provider of the configuration, no static value), so a caller that
forgets the rule never allows more than the configured rule.

The settings package stays tool-neutral: it gets a generic `setting.Guard`
that `setting.Change` calls in the transaction of the change. The guard of
the rule asks the transaction for a `localuser.SignInPathReader`, and fails
closed when the transaction is not one. Each store implements the reader on
the queries of its transaction.

No structure removes the need for the check: the settings and the providers
are two tables that two ports write. The check runs inside the transaction of
each write, and a mutation test proves each guard.

## Contract

```go
// pkg/localuser
var ErrNoSignInPath error          // refusal of the rule
var ErrSignInPathUnavailable error // a read failed; fail closed

type SignInPathReader interface {
	PasswordSignInStored(ctx context.Context) (value string, found bool, err error)
	CountEnabledSignInProviders(ctx context.Context) (int64, error)
}

type SignInPath struct{ /* unexported */ }
func NewSignInPath(configured bool, static *string) SignInPath
func (p SignInPath) Check(ctx context.Context, r SignInPathReader) error // ErrNoSignInPath, ErrSignInPathUnavailable
func (p SignInPath) StaticOff() bool
func (p SignInPath) SettingGuard() setting.Guard

// pkg/setting
type Guard interface {
	CheckChange(ctx context.Context, tx Tx, scope Scope, after Resource) error
}
ChangeInput.Guards []Guard
func (s *Service) WithGuards(guards ...Guard) *Service

// pkg/session (ProviderConfigStore): each method gets the rule as its last argument
UpdateProviderConfig(ctx, p ProviderConfig, e audit.Entry, path localuser.SignInPath) error
DisableProviderConfig(ctx, id string, version int64, updatedAt time.Time, e audit.Entry, path localuser.SignInPath) error
DeleteProviderConfig(ctx, id string, e audit.Entry, path localuser.SignInPath) error
ProviderAdminConfig.SignInPath localuser.SignInPath

// pkg/backup
SwapDecision.SignInPath localuser.SignInPath // not recorded
RestoreConfig.SignInPath localuser.SignInPath
```

The swap returns an error that wraps `localuser.ErrNoSignInPath` and
`backup.ErrCorrupt`. The conformance cases are in
`pkg/store/storetest/signin_path.go`. No API shape, no error code and no
schema changes.
