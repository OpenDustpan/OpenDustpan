//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ldaptest"
)

// ldapBindFileVar is the variable that names the file of the password of
// the service account of the LDAP provider of the flags.
const ldapBindFileVar = "DUSTPAN_LDAP_BIND_PASSWORD_FILE"

// bitsPerByte is the bits of one byte of an address, for the prefix length
// of the allowed range of one address.
const bitsPerByte = 8

// binaryLDAP is the LDAP provider of a binary backend: LDAPTLSProvider over
// LDAPS, with the CA file of the test directory, the allowed range of its one
// address, and the password of the service account in a file.
type binaryLDAP struct {
	url          string
	caFile       string
	passwordFile string
	allowed      string
	// storedPasswordFile is the listed file with the password of the directory of
	// a stored provider. A step writes it with WriteStoredLDAPPassword.
	storedPasswordFile string
	// storedURLs are the directories that may get the password of
	// storedPasswordFile.
	storedURLs []string
}

// args returns the serve arguments of the provider, or none for nil.
func (l *binaryLDAP) args() []string {
	if l == nil {
		return nil
	}

	entries := make([]string, 0, len(l.storedURLs))
	for _, u := range l.storedURLs {
		entries = append(entries, u+"=file:"+l.storedPasswordFile)
	}

	args := []string{
		"--ldap-url", l.url,
		"--ldap-provider", LDAPTLSProvider,
		"--ldap-ca-file", l.caFile,
		"--ldap-allowed-ranges", l.allowed,
		"--ldap-bind-dn", ldaptest.ServiceDN,
		"--ldap-base-dn", ldaptest.BaseDN,
		"--ldap-user-filter", "(&(objectClass=person)(uid={user}))",
		"--ldap-user-name-attribute", "uid",
		"--ldap-subject", "entryUUID",
		"--stored-ldap-allowed-ranges", l.allowed,
	}

	// Each entry has a directory URL, so an env with no stored directory lists no
	// password.
	if len(entries) > 0 {
		args = append(args, "--stored-ldap-password-refs", strings.Join(entries, ","))
	}

	return args
}

// env returns the environment of the provider, or none for nil. It names the
// password file only.
func (l *binaryLDAP) env() []string {
	if l == nil {
		return nil
	}

	return []string{ldapBindFileVar + "=" + l.passwordFile}
}

// writeBinaryLDAP writes the CA file and the password file of dir into the
// directory of the env, and returns the provider of the flags. The allowed
// range holds the one address of the directory. The list of the stored passwords holds
// one entry for each directory of stored.
func writeBinaryLDAP(tb testing.TB, envDir string, dir *ldaptest.Server, stored []*ldaptest.Server) *binaryLDAP {
	tb.Helper()

	u, err := url.Parse(dir.LDAPSURL())
	if err != nil {
		tb.Fatalf("parse the URL of the test directory: %v", err)
	}

	ip := net.ParseIP(u.Hostname())
	if ip == nil || ip.IsLoopback() {
		tb.Fatalf("the server binary refuses the test directory at %q: start it with ldaptest.StartOn", u.Host)
	}

	bits := net.IPv6len * bitsPerByte
	if ip.To4() != nil {
		bits = net.IPv4len * bitsPerByte
	}

	caFile := filepath.Join(envDir, "ldap-ca.pem")
	if err := os.WriteFile(caFile, dir.CertificatePEM(), 0o600); err != nil {
		tb.Fatalf("write the CA file of the test directory: %v", err)
	}

	passwordFile := filepath.Join(envDir, "ldap-bind-password")
	if err := os.WriteFile(passwordFile, []byte(dir.ServicePassword()+"\n"), 0o600); err != nil {
		tb.Fatalf("write the password file of the test directory: %v", err)
	}

	urls := make([]string, 0, len(stored))
	for _, s := range stored {
		urls = append(urls, s.LDAPSURL())
	}

	return &binaryLDAP{
		url:          dir.LDAPSURL(),
		caFile:       caFile,
		passwordFile: passwordFile,
		allowed:      ip.String() + "/" + strconv.Itoa(bits),

		storedPasswordFile: filepath.Join(envDir, "stored-ldap-password"),
		storedURLs:         urls,
	}
}

// WriteStoredLDAPPassword writes the password of the service account of a stored
// LDAP provider into the file that the server binary lists, and returns the
// reference of the file. The server reads the file at each sign-in, so a step can
// call it again with another password.
func (e *Env) WriteStoredLDAPPassword(tb testing.TB, password string) string {
	tb.Helper()

	if e.signIn == nil || e.signIn.storedLDAPFile == "" {
		tb.Fatal("the env lists no password file: use NewEnvWithLDAPBinary")
	}

	path := e.signIn.storedLDAPFile
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		tb.Fatalf("write the password file of the stored provider: %v", err)
	}

	return "file:" + path
}

// LDAPDirectories are the test directories of a server binary.
type LDAPDirectories struct {
	// Static is the directory of the LDAP provider in the flags.
	Static *ldaptest.Server
	// Stored are the directories that may get the password of
	// WriteStoredLDAPPassword.
	Stored []*ldaptest.Server
}

// NewEnvWithLDAPBinary starts the server binary as NewEnvWithRealTimeSignIn
// does, with the LDAP provider LDAPTLSProvider of the directory dirs.Static in
// its flags and the password of the service account in the file of
// ldapBindFileVar. The binary refuses a directory on the loopback,
// so each directory must listen on another address (ldaptest.StartOn with
// PrivateAddress). It always runs the binary.
func NewEnvWithLDAPBinary(
	ctx context.Context, tb testing.TB, cli Install, store Store, dirs LDAPDirectories,
) *Env {
	tb.Helper()

	return startSignInEnvWith(
		ctx,
		tb,
		cli,
		store,
		signInEnvOptions{
			issuer:           nil,
			ldap:             dirs.Static,
			ldapGroups:       false,
			storedLDAP:       dirs.Stored,
			realTime:         true,
			ipAllowlists:     false,
			secretInVariable: false,
			binary:           true,
		},
	)
}

// PrivateAddress returns an IPv4 address of this host in a private range
// that is not the loopback, for example the address of a Docker bridge or of
// the network of a CI runner. It returns false when the host has none.
func PrivateAddress() (net.IP, bool) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, false
	}

	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}

		if ip := n.IP.To4(); ip != nil && ip.IsPrivate() && !ip.IsLoopback() {
			return ip, true
		}
	}

	return nil, false
}

// ErrNoProcessEnvironment reports a platform with no environment file of a
// process.
var ErrNoProcessEnvironment = errors.New("the platform shows no environment of a process")

// ServerEnvironmentHolds reports whether the start environment of the server
// binary of e holds the text value, without returning or logging the
// environment. It reads the environment file of the process, so it works on
// Linux only, and returns ErrNoProcessEnvironment on another platform.
func (e *Env) ServerEnvironmentHolds(tb testing.TB, value string) (bool, error) {
	tb.Helper()

	if e.backendCmd == nil || e.backendCmd.Process == nil {
		tb.Fatal("the env runs no server binary")
	}

	raw, err := os.ReadFile("/proc/" + strconv.Itoa(e.backendCmd.Process.Pid) + "/environ")
	if errors.Is(err, fs.ErrNotExist) {
		return false, ErrNoProcessEnvironment
	}

	if err != nil {
		return false, fmt.Errorf("read the environment of the server binary: %w", err)
	}

	return bytes.Contains(raw, []byte(value)), nil
}
