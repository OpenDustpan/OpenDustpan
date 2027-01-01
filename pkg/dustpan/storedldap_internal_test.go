package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// rowStore gives the same row for each ID, as a store that no check of the API
// protects.
type rowStore struct {
	session.ProviderConfigStore

	row *session.ProviderConfig
}

func (s rowStore) GetProviderConfig(_ context.Context, id string) (session.ProviderConfig, error) {
	p := *s.row
	p.ID = id

	return p, nil
}

// anyPasswords lists each reference for each directory and counts the reads.
type anyPasswords struct{ reads int }

func (p *anyPasswords) Allows(string, string) bool { return true }

func (p *anyPasswords) Password(string, string) (session.Password, error) {
	p.reads++

	return session.NewPassword("bind"), nil
}

// openBindGate lets each bind through.
type openBindGate struct{}

func (openBindGate) BeforeBind(context.Context, string) error { return nil }

// newRowDirectories returns the directories over a store that answers with row. The
// configuration has the static provider static-ldap.
func newRowDirectories(t *testing.T, row *session.ProviderConfig, passwords LDAPPasswords) *directories {
	t.Helper()

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Directory: nil,
		Store:     rowStore{ProviderConfigStore: nil, row: row},
		Secrets:   noSecrets{SecretSealer: nil},
		Now:       time.Now,
		Guard:     nil,
		Static:    []string{"static-ldap"},
		Logger: slog.New(
			slog.DiscardHandler,
		),
		PublicURL:     "",
		CASAllowed:    nil,
		HeaderAllowed: nil,
		Egress:        egress.Rules{Allow: nil, LoopbackForTests: false},
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	cfg := defaultSettings()
	cfg.storedLDAP.Passwords = passwords

	dirs, err := newDirectories(cfg)
	if err != nil {
		t.Fatalf("directories: %v", err)
	}

	dirs.admin = admin

	return dirs
}

// ldapRow returns the row of a stored LDAP provider with no certificate bundle.
func ldapRow() *session.ProviderConfig {
	p := sessiontest.NewDirectoryConfig("corp", "ldaps://dir.example.org")
	p.Directory = []byte(strings.Replace(string(p.Directory), "certificates of the directory", "", 1))

	return &p
}

// TestDirectoriesRefuseARow sends rows that the API never stores straight to the
// lookup of the password sign-in. Each guard of the lookup refuses its row alone.
func TestDirectoriesRefuseARow(t *testing.T) {
	t.Parallel()

	if _, ok, err := newRowDirectories(t, ldapRow(), new(anyPasswords)).PasswordProvider(t.Context(), "corp"); !ok ||
		err != nil {
		t.Fatalf("lookup of a good row = %t, %v; want it", ok, err)
	}

	disabled, other := ldapRow(), ldapRow()
	disabled.Enabled = false
	other.Mode = session.ModeOIDC

	for name, tc := range map[string]struct {
		row *session.ProviderConfig
		id  string
	}{
		"a reserved ID":                 {ldapRow(), session.LocalProviderID},
		"an ID that is not valid":       {ldapRow(), "Not An ID"},
		"an ID of the configuration":    {ldapRow(), "static-ldap"},
		"a disabled provider":           {disabled, "corp"},
		"directory settings in no LDAP": {other, "corp"},
	} {
		got, ok, err := newRowDirectories(t, tc.row, new(anyPasswords)).PasswordProvider(t.Context(), tc.id)
		if ok || err != nil || got.Method != nil {
			t.Errorf("lookup of %s = %+v, %t, %v; want no provider", name, got, ok, err)
		}
	}
}

// TestDirectoryMethodReadsTheSwitch proves that the method checks the switch of the
// provider itself: a disable after the lookup stops the sign-in before the bind.
func TestDirectoryMethodReadsTheSwitch(t *testing.T) {
	t.Parallel()

	row := ldapRow()

	p, ok, err := newRowDirectories(t, row, new(anyPasswords)).PasswordProvider(t.Context(), "corp")
	if err != nil || !ok {
		t.Fatalf("lookup = %t, %v; want the provider", ok, err)
	}

	row.Enabled = false

	_, err = p.Method.Verify(t.Context(), session.Credentials{
		ProviderID: "corp", UserName: "alice", Password: session.NewPassword("x"),
	}, openBindGate{})
	if !errors.Is(err, session.ErrProviderDisabled) {
		t.Fatalf("Verify after a disable = %v, want ErrProviderDisabled", err)
	}
}

// TestDirectoriesWithNoPasswordList proves that a server with no list of the
// operator refuses the settings of a provider, and that its method makes no
// connection.
func TestDirectoriesWithNoPasswordList(t *testing.T) {
	t.Parallel()

	row := ldapRow()
	dirs := newRowDirectories(t, row, nil)

	if err := dirs.check(t.Context(), *row); !errors.Is(err, session.ErrDirectoryPassword) {
		t.Errorf("check with no list = %v, want ErrDirectoryPassword", err)
	}

	p, ok, err := dirs.PasswordProvider(t.Context(), "corp")
	if err != nil || !ok || p.LDAP.BindPasswordSet {
		t.Fatalf("lookup = %+v, %t, %v; want the provider with no password", p, ok, err)
	}

	_, err = p.Method.Verify(t.Context(), session.Credentials{
		ProviderID: "corp", UserName: "alice", Password: session.NewPassword("x"),
	}, openBindGate{})
	if !errors.Is(err, session.ErrMethodUnavailable) || !strings.Contains(err.Error(), storedLDAPRefsFlag) {
		t.Errorf("Verify with no list = %v, want ErrMethodUnavailable with the flag", err)
	}
}

// TestDirectoriesRefuseAWideRange proves that an embedder, which has no flag
// parser, cannot open a range that is too wide.
func TestDirectoriesRefuseAWideRange(t *testing.T) {
	t.Parallel()

	for _, r := range []string{"0.0.0.0/0", "::/0", "127.0.0.0/8", "169.254.0.0/16"} {
		cfg := defaultSettings()
		WithStoredLDAP(StoredLDAP{Passwords: nil, AllowedRanges: []netip.Prefix{netip.MustParsePrefix(r)}})(cfg)

		if _, err := newDirectories(cfg); !errors.Is(err, errLDAPSetup) {
			t.Errorf("directories with the range %s = %v, want errLDAPSetup", r, err)
		}
	}
}

// TestStoredLDAPRowIsNoRedirectProvider proves that the lookup of the redirect
// sign-in finds no LDAP provider, and asks for no client secret.
func TestStoredLDAPRowIsNoRedirectProvider(t *testing.T) {
	t.Parallel()

	dirs := newRowDirectories(t, ldapRow(), new(anyPasswords))
	lookup := newStoredProviders(
		&storedProvidersConfig{
			Admin:         dirs.admin,
			Base:          "https://dustpan.example",
			TLS:           tlspolicy.Policy{},
			Now:           time.Now,
			HTTPClient:    nil,
			Tickets:       nil,
			RootCAs:       nil,
			CASAllowed:    nil,
			HeaderAllowed: nil,
			Loopback:      false,
		},
	)

	got, ok, err := lookup.Provider(t.Context(), "corp")
	if ok || err != nil || got.Method != nil {
		t.Fatalf("redirect lookup of an LDAP provider = %+v, %t, %v; want no provider and no error", got, ok, err)
	}
}
