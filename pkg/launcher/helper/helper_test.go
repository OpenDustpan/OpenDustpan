package helper_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
)

const sampleAnswer = "tok-0123456789"

// fakeLauncher answers the helper socket with answer, or, for an empty
// answer, with the token for the host "dustpan.example.com" and no token
// for any other host. It returns the path of the socket and the kinds of
// the requests that it got.
func fakeLauncher(t *testing.T, answer string) (string, func() []string) {
	t.Helper()

	sock := filepath.Join(t.TempDir(), launcher.SocketHelper)

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	var (
		mu    sync.Mutex
		kinds []string
		done  = make(chan struct{})
	)

	go func() {
		defer close(done)

		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			// The kind is recorded before the answer is written: the call
			// of the helper returns only after it reads the answer.
			req := readRequest(t, conn)

			mu.Lock()
			kinds = append(kinds, req.Kind)
			mu.Unlock()

			writeAnswer(t, conn, req, answer)
		}
	}()

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the socket: %v", closeErr)
		}

		<-done
	})

	return sock, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), kinds...)
	}
}

// readRequest reads one request on conn.
func readRequest(t *testing.T, conn net.Conn) helper.Request {
	t.Helper()

	var req helper.Request

	line, readErr := bufio.NewReader(conn).ReadBytes('\n')
	if readErr != nil || json.Unmarshal(line, &req) != nil {
		t.Errorf("read the request %q: %v", line, readErr)
	}

	return req
}

// writeAnswer writes the answer to req on conn and closes it.
func writeAnswer(t *testing.T, conn net.Conn, req helper.Request, answer string) {
	t.Helper()

	out := answer
	if out == "" {
		out = `{}`
		if req.Host == "dustpan.example.com" {
			out = `{"token":"` + sampleAnswer + `"}`
		}
	}

	if _, err := conn.Write([]byte(out)); err != nil {
		t.Errorf("write the answer: %v", err)
	}

	if err := conn.Close(); err != nil {
		t.Errorf("close the connection: %v", err)
	}
}

// call runs one helper call and returns its output.
func call(t *testing.T, sock string, mode launcher.Mode, stdin string, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	err := helper.Run(t.Context(), &helper.Call{
		Mode: mode, Args: args, Stdin: strings.NewReader(stdin), Stdout: &out, Socket: sock, Dial: helper.UnixDialer,
	})

	return out.String(), err
}

func TestValidHost(t *testing.T) {
	t.Parallel()

	longName := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61)
	for _, host := range []string{
		longName + ".:65535", "[::ffff:192.0.2.1]:443", "git", "Git-1.Example.", "1.example", "x.0x7g", "git:1", "192.0.2.1:65535", "::1", "[::1]", "[2001:db8::1]:443",
	} {
		if !helper.ValidHost(host) {
			t.Errorf("refused valid host %q", host)
		}
	}

	for _, host := range []string{
		"", longName + "b", longName + ".:0000001", "[192.0.2.1]:443", ":", "[]", ".", "-", ".git", "git..test", "-git", "git-", strings.Repeat("a", 64),
		"git:", "git:0", "git:65536", "git:https", "git:1:2", ":443", "[git]:443",
		"999.0.2.1:443", "[192.0.2.1]", "127.1", "1.2.3", "0x7f.1", "2130706433", "git.0X1F", "01.2.3.4", "[::1", "::1]", "[::1]:", "[::1]:0", "[::1]x", "git:0443", "[::1]:0443", "git:+443", "[::1]:443:1", "[::1]]:443", "fe80::1%eth0",
	} {
		if helper.ValidHost(host) {
			t.Errorf("accepted invalid host %q", host)
		}
	}
}

func TestHelperHost(t *testing.T) {
	t.Parallel()

	sock, kinds := fakeLauncher(t, "")
	for _, host := range []string{":", "[]", "canary..test", "[::1]:bad"} {
		out, err := call(t, sock, launcher.ModeGitHelper, "protocol=https\nhost="+host+"\n\n", "get")
		checkHostRefusal(t, out, err)

		out, err = call(t, sock, launcher.ModeOpenTofuHelper, "", "get", host)
		checkHostRefusal(t, out, err)
	}

	if len(kinds()) != 0 {
		t.Fatal("a helper sent a request for an invalid host")
	}

	const ipv6 = "[2001:db8::1]:443"
	out, err := call(t, sock, launcher.ModeGitHelper, "protocol=https\nhost="+ipv6+"\n\n", "get")
	if err != nil || out != "" {
		t.Fatal("unexpected git answer for IPv6")
	}

	out, err = call(t, sock, launcher.ModeOpenTofuHelper, "", "get", ipv6)
	if err != nil || out != "{}\n" {
		t.Fatal("unexpected OpenTofu answer for IPv6")
	}

	if strings.Join(kinds(), ",") != "git,opentofu" {
		t.Fatal("want one request per helper for IPv6")
	}
}

func checkHostRefusal(t *testing.T, out string, err error) {
	t.Helper()

	const want = "helper call is not valid: the host is not a host name"

	if out != "" || err == nil || !errors.Is(err, helper.ErrUsage) || err.Error() != want {
		t.Fatal("want only the host usage error")
	}
}

func TestOpenTofuHelper(t *testing.T) {
	t.Parallel()

	sock, kinds := fakeLauncher(t, "")

	cases := []struct {
		name string
		args []string
		want string
		err  error
	}{
		{"server host", []string{"get", "dustpan.example.com"}, `{"token":"` + sampleAnswer + `"}` + "\n", nil},
		{"other host", []string{"get", "registry.example.com"}, "{}\n", nil},
		{"store", []string{"store", "dustpan.example.com"}, "", helper.ErrUsage},
		{"forget", []string{"forget", "dustpan.example.com"}, "", helper.ErrUsage},
		{"no host", []string{"get"}, "", helper.ErrUsage},
		{"host with a line break", []string{"get", "a\nb"}, "", helper.ErrUsage},
		{"host with a path", []string{"get", "a/b"}, "", helper.ErrUsage},
	}

	for _, tc := range cases {
		got, err := call(t, sock, launcher.ModeOpenTofuHelper, "", tc.args...)
		if !errors.Is(err, tc.err) || got != tc.want {
			t.Errorf("%s: helper = %q, %v; want %q, %v", tc.name, got, err, tc.want, tc.err)
		}
	}

	if got := strings.Join(kinds(), ","); got != "opentofu,opentofu" {
		t.Fatalf("requests = %s, want two requests of the kind opentofu", got)
	}
}

func TestGitHelper(t *testing.T) {
	t.Parallel()

	sock, kinds := fakeLauncher(t, "")
	creds := "username=x-access-token\npassword=" + sampleAnswer + "\n"

	cases := []struct {
		name  string
		op    string
		stdin string
		want  string
		err   error
	}{
		{"https host", "get", "protocol=https\nhost=dustpan.example.com\n\n", creds, nil},
		{"other host", "get", "protocol=https\nhost=other.example.com\n", "", nil},
		{"plain http gets nothing", "get", "protocol=http\nhost=dustpan.example.com\n", "", nil},
		{"store does nothing", "store", "protocol=https\nhost=dustpan.example.com\npassword=x\n", "", nil},
		{"erase does nothing", "erase", "protocol=https\nhost=dustpan.example.com\n", "", nil},
		{"unknown operation", "list", "", "", helper.ErrUsage},
		{"line without a key", "get", "protocol=https\nnothing\n", "", helper.ErrUsage},
		{"hostile host", "get", "protocol=https\nhost=a b\n", "", helper.ErrUsage},
	}

	for _, tc := range cases {
		got, err := call(t, sock, launcher.ModeGitHelper, tc.stdin, tc.op)
		if !errors.Is(err, tc.err) || got != tc.want {
			t.Errorf("%s: helper = %q, %v; want %q, %v", tc.name, got, err, tc.want, tc.err)
		}
	}

	if got := strings.Join(kinds(), ","); got != "git,git" {
		t.Fatalf("requests = %s, want two requests of the kind git", got)
	}
}

func TestHelperFailsClosed(t *testing.T) {
	t.Parallel()

	badSock, _ := fakeLauncher(t, `{"token":"a\nb"}`)
	notJSON, _ := fakeLauncher(t, `not json`)

	cases := []struct {
		name string
		sock string
		mode launcher.Mode
		err  error
	}{
		{"no socket variable", "", launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"relative socket", "helper.sock", launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"other file name", "/tmp/other.sock", launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"no launcher", "/nonexistent/" + launcher.SocketHelper, launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"answer with a line break", badSock, launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"answer not JSON", notJSON, launcher.ModeOpenTofuHelper, helper.ErrNoLauncher},
		{"not a helper mode", badSock, launcher.ModeRun, helper.ErrUsage},
	}

	for _, tc := range cases {
		got, err := call(t, tc.sock, tc.mode, "", "get", "dustpan.example.com")
		if !errors.Is(err, tc.err) || got != "" {
			t.Errorf("%s: helper = %q, %v; want no output and %v", tc.name, got, err, tc.err)
		}
	}
}

// gitAnswerOf returns the answer line of a launcher that gives the token and
// the user name.
func gitAnswerOf(t *testing.T, username, token string) string {
	t.Helper()

	line, err := json.Marshal(helper.Answer{Token: token, Username: username, Refused: ""})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}

	return string(line)
}

// TestGitHelperUsername proves that the git helper prints the user name of
// the answer of the launcher, and its own default for an answer with none.
func TestGitHelperUsername(t *testing.T) {
	t.Parallel()

	const stdin = "protocol=https\nhost=git.example.com\n\n"

	cases := []struct {
		name     string
		username string
		want     string
	}{
		{"a user name in the answer", "oauth2", "username=oauth2\npassword=" + sampleAnswer + "\n"},
		{"no user name in the answer", "", "username=x-access-token\npassword=" + sampleAnswer + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sock, _ := fakeLauncher(t, gitAnswerOf(t, tc.username, sampleAnswer))

			got, err := call(t, sock, launcher.ModeGitHelper, stdin, "get")
			if err != nil || got != tc.want {
				t.Fatalf("helper = %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	t.Run("no token in the answer prints nothing", func(t *testing.T) {
		t.Parallel()

		sock, _ := fakeLauncher(t, gitAnswerOf(t, "oauth2", ""))

		got, err := call(t, sock, launcher.ModeGitHelper, stdin, "get")
		if err != nil || got != "" {
			t.Fatalf("helper = %q, %v; want no output", got, err)
		}
	})
}

// TestGitHelperHostileAnswer sends an answer with a hostile user name or
// token straight to the git helper, as if each check of the server and of
// the launcher had failed. Git reads one key=value line for each field, so a
// line break in a value would add a line, for example another host. The
// helper prints nothing and returns an error that holds neither value.
//
// Removal test: remove the user name check or the token check of
// checkGitAnswer, and the rows of that field print the hostile value.
func TestGitHelperHostileAnswer(t *testing.T) {
	t.Parallel()

	const stdin = "protocol=https\nhost=git.example.com\n\n"

	cases := []struct {
		name     string
		username string
		token    string
		err      error
	}{
		{"a user name with LF", "u\nhost=evil.example.com", sampleAnswer, helper.ErrUsage},
		{"a user name with CR", "u\rx", sampleAnswer, helper.ErrUsage},
		{"a user name with NUL", "u\x00x", sampleAnswer, helper.ErrUsage},
		{"a user name with an escape", "u\x1b[2J", sampleAnswer, helper.ErrUsage},
		{"a user name with a colon", "u:x", sampleAnswer, helper.ErrUsage},
		{"a user name with an equals sign", "u=x", sampleAnswer, helper.ErrUsage},
		{"a token with an escape", "oauth2", sampleAnswer + "\x1b[2J", helper.ErrUsage},
		{"a token with a tab", "oauth2", sampleAnswer + "\tx", helper.ErrUsage},
		{"a token with DEL", "oauth2", sampleAnswer + "\x7f", helper.ErrUsage},
		{"a token with a C1 control", "oauth2", sampleAnswer + "\u0085", helper.ErrUsage},
		// The read of the answer refuses these three before the git check.
		{"a token with LF", "oauth2", sampleAnswer + "\nhost=evil.example.com", helper.ErrNoLauncher},
		{"a token with CR", "oauth2", sampleAnswer + "\r", helper.ErrNoLauncher},
		{"a token with NUL", "oauth2", sampleAnswer + "\x00", helper.ErrNoLauncher},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sock, _ := fakeLauncher(t, gitAnswerOf(t, tc.username, tc.token))

			got, err := call(t, sock, launcher.ModeGitHelper, stdin, "get")
			if !errors.Is(err, tc.err) || got != "" {
				t.Fatalf("helper = %q, %v; want no output and %v", got, err, tc.err)
			}

			if strings.Contains(err.Error(), sampleAnswer) || strings.Contains(err.Error(), "evil") {
				t.Fatalf("the error holds a value of the answer: %v", err)
			}
		})
	}
}
