package signinpath_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errReadDown is the error of a read that fails.
var errReadDown = errors.New("read down")

// pathReader is a signinpath.Reader with fixed answers.
type pathReader struct {
	value    string
	found    bool
	valueErr error
	count    int64
	countErr error
}

func (r pathReader) PasswordSignInStored(context.Context) (string, bool, error) {
	return r.value, r.found, r.valueErr
}

func (r pathReader) CountEnabledSignInProviders(context.Context) (int64, error) {
	return r.count, r.countErr
}

// TestSignInPathCheck is the table of hostile cases of the rule. Each row
// names the guard that it proves: the test fails when the guard goes.
func TestSignInPathCheck(t *testing.T) {
	t.Parallel()

	off := pathReader{value: "false", found: true, valueErr: nil, count: 0, countErr: nil}

	tests := []struct {
		name   string
		path   signinpath.Rule
		reader signinpath.Reader
		want   error
	}{
		{
			name: "stored false and no provider is refused", path: signinpath.New(false, nil), reader: off,
			want: localuser.ErrNoSignInPath,
		},
		{
			name: "the zero rule is the strictest", path: signinpath.Rule{}, reader: off,
			want: localuser.ErrNoSignInPath,
		},
		{
			name: "a negative count is no provider", path: signinpath.Rule{},
			reader: pathReader{value: "false", found: true, valueErr: nil, count: -1, countErr: nil},
			want:   localuser.ErrNoSignInPath,
		},
		{
			name: "an enabled provider keeps a path", path: signinpath.Rule{},
			reader: pathReader{value: "false", found: true, valueErr: nil, count: 1, countErr: nil}, want: nil,
		},
		{
			name: "a provider of the configuration keeps a path", path: signinpath.New(true, nil),
			reader: off, want: nil,
		},
		{
			name: "a provider of the configuration needs no reader", path: signinpath.New(true, nil),
			reader: nil, want: nil,
		},
		{
			name: "the static value wins over the stored value", path: signinpath.New(false, new("true")),
			reader: off, want: nil,
		},
		{
			name: "a static false is refused with a stored true", path: signinpath.New(false, new("false")),
			reader: pathReader{value: "true", found: true, valueErr: nil, count: 0, countErr: nil},
			want:   localuser.ErrNoSignInPath,
		},
		{
			name: "stored true keeps a path", path: signinpath.Rule{},
			reader: pathReader{value: "true", found: true, valueErr: nil, count: 0, countErr: nil}, want: nil,
		},
		{
			name: "no stored value keeps a path", path: signinpath.Rule{},
			reader: pathReader{value: "", found: false, valueErr: nil, count: 0, countErr: nil}, want: nil,
		},
		{
			name: "a stored value that the declaration refuses is the default", path: signinpath.Rule{},
			reader: pathReader{value: "FALSE", found: true, valueErr: nil, count: 0, countErr: nil}, want: nil,
		},
		{
			name: "a nil reader fails closed", path: signinpath.Rule{}, reader: nil,
			want: localuser.ErrSignInPathUnavailable,
		},
		{
			name: "a failed read of the setting fails closed", path: signinpath.Rule{},
			reader: pathReader{value: "", found: false, valueErr: errReadDown, count: 1, countErr: nil},
			want:   localuser.ErrSignInPathUnavailable,
		},
		{
			name: "a failed count fails closed", path: signinpath.Rule{},
			reader: pathReader{value: "false", found: true, valueErr: nil, count: 1, countErr: errReadDown},
			want:   localuser.ErrSignInPathUnavailable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.path.Check(t.Context(), tc.reader)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("Check = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestSignInPathStaticOff proves which configurations a start must check.
func TestSignInPathStaticOff(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path signinpath.Rule
		want bool
	}{
		{name: "static false and no provider", path: signinpath.New(false, new("false")), want: true},
		{name: "static false and a provider", path: signinpath.New(true, new("false")), want: false},
		{name: "static true", path: signinpath.New(false, new("true")), want: false},
		{name: "no static value", path: signinpath.New(false, nil), want: false},
		{name: "the zero rule", path: signinpath.Rule{}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.path.StaticOff(); got != tc.want {
				t.Fatalf("StaticOff = %t, want %t", got, tc.want)
			}
		})
	}
}

// plainTx is a setting.Tx that reads no provider.
type plainTx struct{}

func (plainTx) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return setting.Stored{Values: nil, Revision: 0, Digest: ""}, nil
}
func (plainTx) Put(context.Context, setting.Scope, string, string, int64) error { return nil }
func (plainTx) Remove(context.Context, setting.Scope, string) error             { return nil }
func (plainTx) SetRevision(context.Context, setting.Scope, int64) error         { return nil }
func (plainTx) SetDigest(context.Context, string, int64) error                  { return nil }
func (plainTx) Append(context.Context, audit.Entry) error                       { return nil }

// readerTx is a setting.Tx that also reads the providers through r.
type readerTx struct {
	r pathReader
}

func (readerTx) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	return plainTx{}.Load(ctx, scope)
}
func (readerTx) Put(context.Context, setting.Scope, string, string, int64) error { return nil }
func (readerTx) Remove(context.Context, setting.Scope, string) error             { return nil }
func (readerTx) SetRevision(context.Context, setting.Scope, int64) error         { return nil }
func (readerTx) SetDigest(context.Context, string, int64) error                  { return nil }
func (readerTx) Append(context.Context, audit.Entry) error                       { return nil }

func (tx readerTx) PasswordSignInStored(ctx context.Context) (string, bool, error) {
	return tx.r.PasswordSignInStored(ctx)
}

func (tx readerTx) CountEnabledSignInProviders(ctx context.Context) (int64, error) {
	return tx.r.CountEnabledSignInProviders(ctx)
}

// resourceWith returns the installation resource that holds the password
// sign-in setting with the database value value.
func resourceWith(t *testing.T, value string) setting.Resource {
	t.Helper()

	reg, err := setting.NewRegistry(localuser.SettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	stored := setting.Stored{Values: map[string]string{localuser.SettingEnabled: value}, Revision: 1, Digest: ""}

	return setting.Read(reg, setting.InstallationScope(), nil, stored)
}

// TestSettingGuard is the table of hostile cases of the guard of a settings
// change. The guard reads the value after the change from the resource, not
// from the stored rows.
func TestSettingGuard(t *testing.T) {
	t.Parallel()

	none := readerTx{r: pathReader{
		value: "true", found: true, valueErr: nil, count: 0, countErr: nil,
	}}
	one := readerTx{r: pathReader{
		value: "", found: false, valueErr: nil, count: 1, countErr: nil,
	}}
	broken := readerTx{r: pathReader{
		value: "", found: false, valueErr: nil, count: 0, countErr: errReadDown,
	}}

	tests := []struct {
		name  string
		path  signinpath.Rule
		tx    setting.Tx
		scope setting.Scope
		after setting.Resource
		want  error
	}{
		{
			name: "false with no provider is refused", path: signinpath.Rule{}, tx: none,
			scope: setting.InstallationScope(), after: resourceWith(t, "false"), want: localuser.ErrNoSignInPath,
		},
		{
			name: "false with an enabled provider passes", path: signinpath.Rule{}, tx: one,
			scope: setting.InstallationScope(), after: resourceWith(t, "false"), want: nil,
		},
		{
			name: "true passes", path: signinpath.Rule{}, tx: none,
			scope: setting.InstallationScope(), after: resourceWith(t, "true"), want: nil,
		},
		{
			name: "a provider of the configuration passes", path: signinpath.New(true, nil), tx: none,
			scope: setting.InstallationScope(), after: resourceWith(t, "false"), want: nil,
		},
		{
			name: "a namespace scope has no such setting", path: signinpath.Rule{}, tx: none,
			scope: setting.Scope{Namespace: "acme"}, after: resourceWith(t, "false"), want: nil,
		},
		{
			name: "a resource with no declaration passes", path: signinpath.Rule{}, tx: none,
			scope: setting.InstallationScope(), after: setting.Resource{Items: nil, Revision: 1}, want: nil,
		},
		{
			name:  "a transaction that reads no provider fails closed",
			path:  signinpath.Rule{},
			tx:    plainTx{},
			scope: setting.InstallationScope(),
			after: resourceWith(t, "false"),
			want:  localuser.ErrSignInPathUnavailable,
		},
		{
			name:  "a nil transaction fails closed",
			path:  signinpath.Rule{},
			tx:    nil,
			scope: setting.InstallationScope(),
			after: resourceWith(t, "false"),
			want:  localuser.ErrSignInPathUnavailable,
		},
		{
			name:  "a failed count fails closed",
			path:  signinpath.Rule{},
			tx:    broken,
			scope: setting.InstallationScope(),
			after: resourceWith(t, "false"),
			want:  localuser.ErrSignInPathUnavailable,
		},
		{
			name: "a transaction that reads no provider passes for true", path: signinpath.Rule{}, tx: plainTx{},
			scope: setting.InstallationScope(), after: resourceWith(t, "true"), want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.path.CheckChange(t.Context(), tc.tx, tc.scope, tc.after)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("CheckChange = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestCheckWrite proves that a write with no guard gets the strictest rule,
// and that the guard of a write reads the stored value through the reader.
func TestCheckWrite(t *testing.T) {
	t.Parallel()

	off := pathReader{value: "false", found: true, valueErr: nil, count: 0, countErr: nil}

	tests := []struct {
		name  string
		guard setting.Guard
		rd    signinpath.Reader
		want  error
	}{
		{name: "no guard is the strictest rule", guard: nil, rd: off, want: localuser.ErrNoSignInPath},
		{name: "the zero rule", guard: signinpath.Rule{}, rd: off, want: localuser.ErrNoSignInPath},
		{name: "a provider of the configuration", guard: signinpath.New(true, nil), rd: off, want: nil},
		{
			name: "a stored true", guard: nil,
			rd: pathReader{value: "true", found: true, valueErr: nil, count: 0, countErr: nil}, want: nil,
		},
		{name: "no reader fails closed", guard: nil, rd: nil, want: localuser.ErrSignInPathUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := signinpath.CheckWrite(t.Context(), tc.guard, tc.rd)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("CheckWrite = %v, want %v", err, tc.want)
			}
		})
	}
}
