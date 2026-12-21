// Package helper is the client side of the credentials helpers of the
// launcher: the credentials helper of OpenTofu and the git credential
// helper. A tool starts the launcher binary under the name of a helper. The
// helper asks the launcher of the step over SocketHelper, with one line of
// JSON, and writes the answer in the form that the tool reads. It never
// holds a credential beyond one answer, and never reads one from a
// variable.
package helper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

var (
	// ErrUsage reports a helper call that the helper does not accept.
	ErrUsage = errors.New("helper call is not valid")
	// ErrNoLauncher reports a helper that cannot reach the launcher of the
	// step: the launcher answers only during a step of the role tool.
	ErrNoLauncher = errors.New("the launcher of the step does not answer")
)

// Kinds of a Request.
const (
	KindOpenTofu = "opentofu"
	KindGit      = "git"
)

// Request is the one line of JSON that a helper sends on the socket.
type Request struct {
	Kind string `json:"kind"`
	Host string `json:"host"`
}

// Answer is the one line of JSON that the launcher answers. An empty token
// means no credential for the host. Username is the user name that git sends
// with the token; an empty user name takes the default of the git helper.
type Answer struct {
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
}

// Limits of a helper call.
const (
	// MaxHost is the longest host, with its port.
	MaxHost = 261
	// MaxInput is the most bytes that the git helper reads from git.
	MaxInput = 64 << 10
	// MaxAnswer is the most bytes of an answer of the launcher.
	MaxAnswer = 16 << 10
	// Timeout is the longest wait for the launcher.
	Timeout = 30 * time.Second
	// gitUser is the user name of a token of a forge for git over HTTPS.
	gitUser = "x-access-token"
)

// Dialer opens the connection to the socket at path.
type Dialer func(ctx context.Context, path string) (net.Conn, error)

// UnixDialer is the Dialer of a Unix socket.
func UnixDialer(ctx context.Context, path string) (net.Conn, error) {
	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("dial the helper socket: %w", err)
	}

	return conn, nil
}

// Call is one start of a helper.
type Call struct {
	Mode launcher.Mode
	// Args are the arguments after the program name.
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	// Socket is the path of SocketHelper, from launcher.EnvHelperSocket.
	Socket string
	Dial   Dialer
}

// Run runs one helper call. It returns an error that wraps ErrUsage for a
// call that it does not accept, and ErrNoLauncher when the launcher does
// not answer. The error never holds a token.
func Run(ctx context.Context, c *Call) error {
	if err := checkSocket(c.Socket); err != nil {
		return err
	}

	if c.Mode == launcher.ModeOpenTofuHelper {
		return openTofu(ctx, c)
	}

	if c.Mode == launcher.ModeGitHelper {
		return git(ctx, c)
	}

	return fmt.Errorf("%w: mode %q is not a helper", ErrUsage, c.Mode)
}

// checkSocket refuses a socket path that is not absolute or that does not
// name SocketHelper.
func checkSocket(p string) error {
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p || filepath.Base(p) != launcher.SocketHelper {
		return fmt.Errorf("%w: %s names no helper socket", ErrNoLauncher, launcher.EnvHelperSocket)
	}

	return nil
}

// openTofu answers "get <host>" of the credentials helper protocol of
// OpenTofu. It refuses "store" and "forget": the launcher keeps no
// credential that a tool gives.
func openTofu(ctx context.Context, c *Call) error {
	if len(c.Args) != 2 || c.Args[0] != "get" {
		return fmt.Errorf("%w: the OpenTofu helper takes only \"get <host>\"", ErrUsage)
	}

	host := c.Args[1]
	if !ValidHost(host) {
		return fmt.Errorf("%w: the host is not a host name", ErrUsage)
	}

	ans, err := ask(ctx, c, Request{Kind: KindOpenTofu, Host: host})
	if err != nil {
		return err
	}

	out := []byte("{}\n")

	if ans.Token != "" {
		b, encErr := json.Marshal(map[string]string{"token": ans.Token})
		if encErr != nil {
			return fmt.Errorf("encode the answer of the helper: %w", encErr)
		}

		b = append(b, '\n')
		out = b
	}

	if _, err = c.Stdout.Write(out); err != nil {
		return fmt.Errorf("write the answer of the helper: %w", err)
	}

	return nil
}

// git answers "get" of the git credential protocol. It reads "store" and
// "erase" and does nothing: the launcher keeps no credential that git
// gives.
func git(ctx context.Context, c *Call) error {
	if len(c.Args) != 1 {
		return fmt.Errorf("%w: the git helper takes one operation", ErrUsage)
	}

	attrs, err := readAttrs(c.Stdin)
	if err != nil {
		return err
	}

	switch c.Args[0] {
	case "store", "erase":
		return nil
	case "get":
	default:
		return fmt.Errorf("%w: unknown git helper operation", ErrUsage)
	}

	if attrs["protocol"] != "https" {
		// No token leaves the launcher for a connection without TLS.
		return nil
	}

	host := attrs["host"]
	if !ValidHost(host) {
		return fmt.Errorf("%w: the host is not a host name", ErrUsage)
	}

	ans, err := ask(ctx, c, Request{Kind: KindGit, Host: host})
	if err != nil || ans.Token == "" {
		return err
	}

	return writeGitAnswer(c.Stdout, ans)
}

// writeGitAnswer writes the user name and the token of ans in the form that
// git reads. An answer with no user name takes gitUser. It writes nothing for
// an answer that checkGitAnswer refuses.
func writeGitAnswer(w io.Writer, ans Answer) error {
	username := gitUser
	if ans.Username != "" {
		username = ans.Username
	}

	if err := checkGitAnswer(username, ans.Token); err != nil {
		return err
	}

	if _, err := fmt.Fprintf(w, "username=%s\npassword=%s\n", username, ans.Token); err != nil {
		return fmt.Errorf("write the answer of the helper: %w", err)
	}

	return nil
}

// checkGitAnswer refuses a user name or a token that would change the lines
// that git reads. It allows visible ASCII characters only, and no ':' or '='
// in the user name. Git reads one "key=value" line for each field, so a line
// break in a value adds a line, for example another host. The error never
// holds the user name or the token.
//
// Defense in depth: the server and the launcher check both values before the
// launcher answers. This check stays so that an answer of a launcher that
// skips a check never adds a line to the output of the helper.
func checkGitAnswer(username, token string) error {
	if !visibleASCII(username) || strings.ContainsAny(username, ":=") {
		return fmt.Errorf("%w: the user name of the answer holds a character that is not allowed", ErrUsage)
	}

	if !visibleASCII(token) {
		return fmt.Errorf("%w: the token of the answer holds a character that is not allowed", ErrUsage)
	}

	return nil
}

// visibleASCII reports whether each character of s is a visible ASCII
// character: no space, no control character such as a line break or a NUL,
// and no character above '~'.
func visibleASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r < '!' || r > '~'
	})
}

// readAttrs reads the "key=value" lines that git sends, up to a blank line
// or the end.
func readAttrs(r io.Reader) (map[string]string, error) {
	attrs := make(map[string]string)
	sc := bufio.NewScanner(io.LimitReader(r, MaxInput))

	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}

		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%w: git sent a line that is not key=value", ErrUsage)
		}

		attrs[k] = v
	}

	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: read the input of git: %w", ErrUsage, err)
	}

	return attrs, nil
}

// ValidHost reports whether h is an ASCII host name or an IP address.
// A port is optional. An IPv6 address with a port needs brackets.
func ValidHost(h string) bool {
	// Defense in depth: the name and the address checks below have their own
	// length limits. This check stays so that a later change of those checks
	// cannot accept a host longer than MaxHost.
	if h == "" || len(h) > MaxHost || strings.Contains(h, "%") {
		return false
	}

	if h[0] == '[' || strings.Count(h, ":") > 1 {
		return validIPv6(h)
	}

	host, port, hasPort := strings.Cut(h, ":")
	if hasPort && !validPort(port) {
		return false
	}

	return validName(host)
}

// validPort reports whether p is a port number from 1 to 65535 in decimal
// digits with no leading zero. Another spelling of a port is refused, not
// changed.
func validPort(p string) bool {
	// Defense in depth: strconv.ParseUint refuses a sign or another character
	// too. This allowlist of digits stays so that the check does not depend on
	// the syntax that the parser accepts.
	if p == "" || p[0] == '0' || strings.Trim(p, "0123456789") != "" {
		return false
	}

	_, err := strconv.ParseUint(p, 10, 16)

	return err == nil
}

func validIPv6(host string) bool {
	if host[0] == '[' {
		if host[len(host)-1] != ']' {
			addr, port, ok := strings.Cut(host, "]:")
			if !ok || !validPort(port) {
				return false
			}

			host = addr + "]"
		}

		host = host[1 : len(host)-1]
	}

	addr, err := netip.ParseAddr(host)

	return err == nil && addr.Is6()
}

var (
	hostLabel    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	numericLabel = regexp.MustCompile(`^(\d+|0[xX][0-9a-fA-F]*)$`)
)

func validName(host string) bool {
	const (
		maxName  = 253
		ipv4Dots = 3
	)

	name := strings.TrimSuffix(host, ".")
	if len(name) > maxName {
		return false
	}

	// A dotted decimal address must have four valid octets.
	if strings.Count(name, ".") == ipv4Dots && strings.Trim(name, "0123456789.") == "" {
		addr, err := netip.ParseAddr(name)

		// Defense in depth: only digits and dots reach this parse, so the
		// address cannot be IPv6. The Is4 check stays so that the branch does
		// not depend on that filter.
		return err == nil && addr.Is4()
	}

	// A resolver can read a name that ends in a number as a short or a
	// hexadecimal IPv4 address, for example "127.1" or "0x7f.1". No top-level
	// domain is a number, so refuse such a name.
	last := name[strings.LastIndexByte(name, '.')+1:]
	if numericLabel.MatchString(last) {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}

	return true
}

// ask sends req to the launcher and returns its answer.
func ask(ctx context.Context, c *Call, req Request) (Answer, error) {
	var none Answer

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	conn, err := c.Dial(ctx, c.Socket)
	if err != nil {
		return none, fmt.Errorf("%w: %w", ErrNoLauncher, err)
	}

	ans, err := exchange(ctx, conn, req)
	if closeErr := conn.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("%w: close the connection: %w", ErrNoLauncher, closeErr)
	}

	if err != nil {
		return none, err
	}

	return ans, nil
}

// exchange sends req on conn and reads the answer.
func exchange(ctx context.Context, conn net.Conn, req Request) (Answer, error) {
	var none Answer

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return none, fmt.Errorf("%w: set the deadline: %w", ErrNoLauncher, err)
		}
	}

	line, err := json.Marshal(req)
	if err != nil {
		return none, fmt.Errorf("encode the helper request: %w", err)
	}

	if _, err = conn.Write(append(line, '\n')); err != nil {
		return none, fmt.Errorf("%w: send the request: %w", ErrNoLauncher, err)
	}

	raw, err := io.ReadAll(io.LimitReader(conn, MaxAnswer+1))
	if err != nil || len(raw) > MaxAnswer {
		return none, fmt.Errorf("%w: the answer is not readable", ErrNoLauncher)
	}

	var ans Answer
	if err = json.Unmarshal(raw, &ans); err != nil {
		return none, fmt.Errorf("%w: the answer is not valid", ErrNoLauncher)
	}

	if strings.ContainsAny(ans.Token, "\r\n\x00") {
		// Defense in depth: the launcher answers only tokens that it got
		// from the server; this check stays so that an answer never adds a
		// line to the output that a tool reads.
		return none, fmt.Errorf("%w: the answer holds a line break", ErrNoLauncher)
	}

	return ans, nil
}
