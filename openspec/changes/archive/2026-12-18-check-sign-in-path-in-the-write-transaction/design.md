## Structure

The rule has one source: `signinpath.Rule` in `internal/signinpath`. Its
fields are unexported, and only `signinpath.New` sets them. The zero value is
the strictest rule (no identity provider of the configuration, no static
value), and a nil guard gets the zero value, so a caller that forgets the
rule never allows more than the configured rule.

The rule is a `setting.Guard`, a generic port of the tool-neutral settings
package that `setting.Change` calls in the transaction of the change. The
provider port, the provider admin and the restore take a `setting.Guard`
too, so the public packages name no new type: the SDK check of `pkg/`
refuses an exported type that no SDK root reaches. The guard asks the
transaction for a `signinpath.Reader`, and fails closed when the
transaction is not one. Each store implements the reader on the queries of
its transaction. The sentinel errors stay in `pkg/localuser`.

No structure removes the need for the check: the settings and the providers
are two tables that two ports write. The check runs inside the transaction of
each write, and a mutation test proves each guard.

## Contract

```go
// pkg/localuser
var ErrNoSignInPath error          // refusal of the rule
var ErrSignInPathUnavailable error // a read failed; fail closed

// internal/signinpath
type Reader interface {
	PasswordSignInStored(ctx context.Context) (value string, found bool, err error)
	CountEnabledSignInProviders(ctx context.Context) (int64, error)
}
type Rule struct{ /* unexported */ } // implements setting.Guard
func New(configured bool, static *string) Rule
func (r Rule) Check(ctx context.Context, rd Reader) error // ErrNoSignInPath, ErrSignInPathUnavailable
func (r Rule) StaticOff() bool
func CheckWrite(ctx context.Context, guard setting.Guard, rd Reader) error // nil guard: strictest rule

// pkg/setting
type Guard interface {
	CheckChange(ctx context.Context, tx Tx, scope Scope, after Resource) error
}
ChangeInput.Guards []Guard
func (s *Service) WithGuards(guards ...Guard) *Service

// pkg/session (ProviderConfigStore): each write that can remove a provider takes a guard
UpdateProviderConfig(ctx, p ProviderConfig, e audit.Entry, guard setting.Guard) error
DisableProviderConfig(ctx, p ProviderConfig, e audit.Entry, guard setting.Guard) error // p.ID, p.Version (stored+1), p.UpdatedAt
DeleteProviderConfig(ctx, id string, e audit.Entry, guard setting.Guard) error
ProviderAdminConfig.Guard setting.Guard

// pkg/backup
SwapDecision.Guard setting.Guard // not recorded
RestoreConfig.Guard setting.Guard
```

The swap returns an error that wraps `localuser.ErrNoSignInPath` and
`backup.ErrCorrupt`. The conformance cases are in
`pkg/store/storetest/signin_path.go`. No API shape, no error code and no
schema changes.
