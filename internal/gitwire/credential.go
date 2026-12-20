package gitwire

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
)

// Credential is a user name and a secret for one host. Only NewCredential
// makes one, so each credential names its host, and the client sends it to
// no other host.
type Credential struct {
	host     string
	username string
	secret   []byte
}

// NewCredential returns the credential of username and secret for host,
// which is the host of an https URL, with its port when the URL has one. It
// returns ErrInvalid for an empty value, a user name with ':', or a value
// with a control character.
func NewCredential(host, username string, secret []byte) (Credential, error) {
	if host == "" || username == "" || len(secret) == 0 || strings.Contains(username, ":") ||
		hasControl(host) || hasControl(username) || hasControl(string(secret)) {
		return Credential{}, fmt.Errorf("%w: the credential needs a host, a user name with no ':' and a secret, "+
			"with no control character", ErrInvalid)
	}

	return Credential{host: host, username: username, secret: secret}, nil
}

// Format prints the host of the credential for every format verb, and never
// the user name or the secret. Without it, a verb for numbers or characters,
// such as %d or %c, prints the bytes of the secret.
func (c Credential) Format(f fmt.State, _ rune) {
	// A failed write has no caller to tell: fmt gives the state no error path.
	if _, err := io.WriteString(f, c.String()); err != nil {
		return
	}
}

// String returns the host of the credential, and never the secret.
func (c Credential) String() string {
	return "credential for " + c.host
}

// LogValue returns the same text as String, so that a log line never holds
// the secret.
func (c Credential) LogValue() slog.Value {
	return slog.StringValue(c.String())
}

// matches reports whether req goes over HTTPS to the host of the
// credential.
func (c Credential) matches(req *http.Request) bool {
	return req.URL != nil && req.URL.Scheme == schemeHTTPS && strings.EqualFold(req.URL.Host, c.host)
}

// hasControl reports whether s holds an ASCII control character.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == del })
}

// del is the ASCII character DEL.
const del = 0x7f
