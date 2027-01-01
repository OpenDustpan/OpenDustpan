// Package passwordref resolves the reference to a password that the operator
// gives to the server. A setting that a site administrator changes through the
// API holds only the reference: "env:NAME" for a variable, or "file:/path" for
// a file. The operator lists each reference that the API can use, with the URL of
// the directory that may get the password. A reference outside this list gives
// nothing, and a listed reference gives nothing for another directory. So a site
// administrator cannot make the server read another variable or another file, and
// cannot send a listed password to a directory that the operator did not name.
package passwordref

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/secretfile"
	"opendustpan.org/opendustpan/pkg/session"
)

// Limits of the references.
const (
	// MaxEntries is the largest number of entries of one Allowlist.
	MaxEntries = 64
	// MaxRef is the longest reference, in bytes.
	MaxRef = 1024
	// MaxPassword is the longest password, in bytes.
	MaxPassword = 1024
)

// Forms of a reference.
const (
	envForm  = "env:"
	fileForm = "file:"
)

// OwnPrefix starts each variable of the server that a reference can name. A
// reference to another variable that starts with "DUSTPAN_" is refused, because
// these variables hold the keys and the settings of the server.
const OwnPrefix = "DUSTPAN_LDAP_PASSWORD_"

// serverPrefix starts each variable of the server.
const serverPrefix = "DUSTPAN_"

// entryForm is the form of an entry, for the text of an error.
const entryForm = "<directory URL>=<reference>, for example " +
	"ldaps://ldap.example.org=env:DUSTPAN_LDAP_PASSWORD_CORP"

// variableName is the form of the name of a variable.
var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Errors of the references.
var (
	// ErrRef reports a reference of a form that no Allowlist can hold.
	ErrRef = errors.New("the password reference is not valid")
	// ErrEntry reports an entry of the list that does not name one directory and
	// one reference.
	ErrEntry = errors.New("the entry of the password list is not valid")
	// ErrOtherDirectory reports a listed reference and a directory that no entry
	// of the operator names together with it.
	ErrOtherDirectory = errors.New("the operator did not list the password reference for this directory")
	// ErrNotAllowed reports a reference that the operator did not list.
	ErrNotAllowed = errors.New("the password reference is not on the list of the operator")
	// ErrNoPassword reports a listed reference whose value cannot be a
	// password: it is missing, empty, too long or not plain text.
	ErrNoPassword = errors.New("the password reference gives no password")
)

// Environment reads and clears the variables of the process.
type Environment struct {
	// Lookup returns the value of a variable and whether it is set.
	Lookup func(name string) (string, bool)
	// Unset removes a variable.
	Unset func(name string) error
}

// entry is one entry of the list: the URL of a directory in the form of
// session.NormalizeDirectoryURL, and the reference whose password it may get.
type entry struct {
	url string
	ref string
}

// Allowlist holds the entries that the operator listed. The zero value allows
// no reference. An Allowlist does not change, so goroutines can share it.
type Allowlist struct {
	// variables holds the values that the variables had at the start. The
	// value of a variable that gives no password is the zero Password.
	// Each value is behind a function: a print of the Allowlist, or of a struct
	// that holds it, shows an address and never a password.
	variables map[string]func() session.Password
	entries   map[entry]struct{}
}

// New returns the Allowlist of list. An entry has the form
// "<directory URL>=<reference>". One reference can have several entries. New
// reads the value of each listed variable and clears the variable, so that no
// child process gets the password. It clears each variable also when it returns
// an error for another entry. It opens no file: Password reads a file at each
// call. It returns an error that matches ErrEntry for an entry with no directory
// URL, for an entry that is in the list two times and for more than MaxEntries
// entries, and one that matches ErrRef for a reference that is not valid. No error
// holds the text of an entry with a wrong form, because that text can be a
// password.
func New(list []string, env Environment) (*Allowlist, error) {
	if len(list) > MaxEntries {
		return nil, errors.Join(
			fmt.Errorf("%w: the list holds %d entries, and the limit is %d", ErrEntry, len(list), MaxEntries),
			clearVariables(list, env),
		)
	}

	a := &Allowlist{variables: map[string]func() session.Password{}, entries: map[entry]struct{}{}}

	var errs []error

	for i, text := range list {
		if err := a.add(text, env); err != nil {
			errs = append(errs, fmt.Errorf("entry %d: %w", i+1, err))
		}
	}

	if len(errs) > 0 {
		return nil, errors.Join(append(errs, clearVariables(list, env))...)
	}

	return a, nil
}

// clearVariables clears each variable that an entry of list names, also in an
// entry with no valid directory URL.
func clearVariables(list []string, env Environment) error {
	var errs []error

	for _, text := range list {
		ref := text
		if _, after, ok := strings.Cut(text, "="); ok {
			ref = after
		}

		if name, ok := strings.CutPrefix(ref, envForm); ok && Check(ref) == nil {
			errs = append(errs, env.Unset(name))
		}
	}

	return errors.Join(errs...)
}

// parseEntry returns the entry of text. It splits at the first "=": no directory
// URL holds one, and the path of a file can hold one.
func parseEntry(text string) (entry, error) {
	raw, ref, ok := strings.Cut(text, "=")
	if !ok {
		return entry{}, fmt.Errorf("%w: it names no directory, so use %s", ErrEntry, entryForm)
	}

	u, err := directoryURL(raw)
	if err != nil {
		return entry{}, fmt.Errorf("%w: the part before the first = is not the URL of a directory, so use %s",
			ErrEntry, entryForm)
	}

	if err := Check(ref); err != nil {
		return entry{}, err
	}

	return entry{url: u, ref: ref}, nil
}

// directoryURL returns the normal form of the directory URL raw. It refuses a
// host that is not an IP address with no zone or a DNS name in ASCII, and so each
// wildcard.
func directoryURL(raw string) (string, error) {
	n, err := session.NormalizeDirectoryURL(raw)
	if err != nil {
		return "", fmt.Errorf("the directory URL: %w", err)
	}

	if !session.ValidDirectoryHost(n) {
		return "", session.ErrDirectoryURL
	}

	return n, nil
}

// Check returns an error that matches ErrRef when ref does not have the form of
// a reference. It does not say that an Allowlist holds ref. It does not change
// ref to make it valid.
func Check(ref string) error {
	if len(ref) > MaxRef || !utf8.ValidString(ref) || ident.HasHidden(ref) {
		return fmt.Errorf("%w: it has more than %d bytes, a hidden character or text that is not UTF-8", ErrRef, MaxRef)
	}

	if name, ok := strings.CutPrefix(ref, envForm); ok {
		return checkVariable(name)
	}

	path, ok := strings.CutPrefix(ref, fileForm)
	if !ok {
		return fmt.Errorf("%w: use env:NAME for a variable or file:/path for a file", ErrRef)
	}

	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return fmt.Errorf("%w: the path of a file must be absolute, with no empty part and no dot part", ErrRef)
	}

	return nil
}

// checkVariable checks the name of the variable of a reference.
func checkVariable(name string) error {
	if !variableName.MatchString(name) {
		return fmt.Errorf(
			"%w: the name of a variable has 1 to 128 ASCII letters, digits and underscores and cannot start with a digit",
			ErrRef,
		)
	}

	if strings.HasPrefix(strings.ToUpper(name), serverPrefix) &&
		(!strings.HasPrefix(name, OwnPrefix) || name == OwnPrefix) {
		return fmt.Errorf(
			"%w: %s is a variable of the server, so use a name that starts with %s",
			ErrRef,
			name,
			OwnPrefix,
		)
	}

	return nil
}

// Allows reports whether an entry of the operator names the directory URL rawURL
// together with ref. It compares the whole URL in its normal form, so the scheme,
// the host and the port must agree.
func (a *Allowlist) Allows(rawURL, ref string) bool {
	return a.allow(rawURL, ref) == nil
}

// Password returns the password of ref for the directory at rawURL: the value
// that a variable had at the start, or the text that a file has now, without one
// line ending at its end. It returns an error that matches ErrNotAllowed for a
// reference that the operator did not list, ErrOtherDirectory for a directory
// that the operator did not list with ref, and ErrNoPassword when the value cannot
// be a password. No error holds the value.
func (a *Allowlist) Password(rawURL, ref string) (session.Password, error) {
	none := session.NewPassword("")

	// Defense in depth: the create, the change and the rebind of a provider check
	// the list too. This check stays, so that a stored provider from another list
	// or with another URL gives nothing. It does not rely on these checks.
	if err := a.allow(rawURL, ref); err != nil {
		return none, err
	}

	if value, ok := a.variables[ref]; ok {
		p := value()
		if p.Reveal() == "" {
			return none, fmt.Errorf(
				"%s: %w: the variable was missing, empty or not valid at the start",
				ref,
				ErrNoPassword,
			)
		}

		return p, nil
	}

	raw, err := secretfile.Read(strings.TrimPrefix(ref, fileForm), ref)
	if err != nil {
		return none, fmt.Errorf("%w: %w", ErrNoPassword, err)
	}

	text := secretfile.TrimLineEnd(string(raw))
	if err := checkPassword(text); err != nil {
		return none, fmt.Errorf("%s: %w", ref, err)
	}

	return session.NewPassword(text), nil
}

// add adds the entry of text to a. It reads a variable at its first entry only.
func (a *Allowlist) add(text string, env Environment) error {
	e, err := parseEntry(text)
	if err != nil {
		return err
	}

	if _, twice := a.entries[e]; twice {
		return fmt.Errorf("%w: %s=%s is in the list two times", ErrEntry, e.url, e.ref)
	}

	a.entries[e] = struct{}{}

	name, isVariable := strings.CutPrefix(e.ref, envForm)
	if _, known := a.variables[e.ref]; known || !isVariable {
		return nil
	}

	value, _ := env.Lookup(name)
	if err := env.Unset(name); err != nil {
		return fmt.Errorf("%s: clear the variable: %w", name, err)
	}

	if checkPassword(value) != nil {
		value = ""
	}

	password := session.NewPassword(value)
	a.variables[e.ref] = func() session.Password { return password }

	return nil
}

// allow returns nil for a listed pair of rawURL and ref, ErrNotAllowed for a
// reference that no entry holds, and ErrOtherDirectory for a listed reference with
// another directory.
func (a *Allowlist) allow(rawURL, ref string) error {
	if a == nil || !a.listed(ref) {
		return ErrNotAllowed
	}

	u, err := directoryURL(rawURL)
	if err != nil {
		return ErrOtherDirectory
	}

	if _, ok := a.entries[entry{url: u, ref: ref}]; !ok {
		return ErrOtherDirectory
	}

	return nil
}

// listed reports whether an entry holds ref.
func (a *Allowlist) listed(ref string) bool {
	for e := range a.entries {
		if e.ref == ref {
			return true
		}
	}

	return false
}

// checkPassword returns an error that matches ErrNoPassword for a text that
// cannot be a password. An empty password would make a bind with no
// authentication.
func checkPassword(text string) error {
	switch {
	case strings.TrimSpace(text) == "":
		return fmt.Errorf("%w: the value is empty", ErrNoPassword)
	case len(text) > MaxPassword:
		return fmt.Errorf("%w: the value has more than %d bytes", ErrNoPassword, MaxPassword)
	case strings.ToValidUTF8(text, "") != text || ident.HasHidden(text):
		return fmt.Errorf("%w: the value holds a hidden character or text that is not UTF-8", ErrNoPassword)
	default:
		return nil
	}
}
