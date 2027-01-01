package main

import (
	"opendustpan.org/opendustpan/internal/passwordref"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress"
)

// Flags of what the LDAP providers of the API may use of the host.
const (
	storedLDAPRangesFlag = "stored-ldap-allowed-ranges"
	storedLDAPRefsFlag   = "stored-ldap-password-refs"
)

// storedLDAPOptions returns the options of the LDAP providers that the API keeps:
// the private ranges and the listed bind passwords. It reads each listed variable
// and clears it, so that a child process does not inherit the password. It returns
// no option when neither flag is set: the server then refuses each LDAP provider
// of the API.
func (l *ldapFlags) storedLDAPOptions(
	getenv func(string) (string, bool), unsetenv func(string) error,
) ([]dustpan.Option, error) {
	refs, cidrs := splitList(l.storedPasswordRefs), splitList(l.storedRanges)
	if len(refs)+len(cidrs) == 0 {
		return []dustpan.Option{}, nil
	}

	passwords, err := passwordref.New(refs, passwordref.Environment{
		Lookup: getenv, Unset: unsetenv,
	})
	if err != nil {
		return nil, refuse(storedLDAPRefsFlag, errStoredLDAPRefs, err)
	}

	ranges, err := egress.ParseAllowedRanges(cidrs)
	if err != nil {
		return nil, refuse(storedLDAPRangesFlag, errRanges, err)
	}

	return []dustpan.Option{
		dustpan.WithStoredLDAP(dustpan.StoredLDAP{Passwords: passwords, AllowedRanges: ranges}),
	}, nil
}

// checkStoredLDAPFlags refuses a stored LDAP setting that the start cannot use
// when it reads the values of the flags: the syntax of each bind password
// reference and of each allowed range. It reads no password and clears no
// variable: the start clears the variables after its checks.
func (f *serveFlags) checkStoredLDAPFlags() error {
	refs := splitList(f.ldap.storedPasswordRefs)
	if len(refs) > 0 {
		env := passwordref.Environment{
			Lookup: func(string) (string, bool) { return "", false },
			Unset:  func(string) error { return nil },
		}
		if _, err := passwordref.New(refs, env); err != nil {
			return refuse(storedLDAPRefsFlag, errStoredLDAPRefs, err)
		}
	}

	cidrs := splitList(f.ldap.storedRanges)
	if len(cidrs) > 0 {
		if _, err := egress.ParseAllowedRanges(cidrs); err != nil {
			return refuse(storedLDAPRangesFlag, errRanges, err)
		}
	}

	f.passed(storedLDAPRangesFlag, storedLDAPRefsFlag)

	return nil
}
