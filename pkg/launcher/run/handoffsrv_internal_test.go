package run

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const workloadUID = 10002

var errNoPeerCred = errors.New("no peer credentials")

// testKey returns the key of the claim of the tests.
func testKey() []byte { return bytes.Repeat([]byte{0x5a}, HandoffKeyBytes) }

// testGrant returns the grant of the tool step of the tests.
func testGrant() handoffGrant {
	return handoffGrant{files: []protocol.CredentialFile{
		{Name: "kubeconfig", Content: []byte("token-of-the-step"), PathVariable: "KUBECONFIG"},
	}}
}

// handoffCase is one connection to the handoff socket.
type handoffCase struct {
	name    string
	uid     uint32
	peerErr error
	lines   string
	toolRun bool
	late    bool
	want    protocol.HelperDeniedReason
	files   bool
}

// exchange serves one connection with tc on a real Unix socket and returns the
// answer of the helper and the server.
func exchange(t *testing.T, tc *handoffCase) (string, *handoffServer) {
	t.Helper()

	return exchangeWith(t, tc, func(*handoffConfig) {})
}

// exchangeWith is exchange with a change of the configuration of the server.
func exchangeWith(t *testing.T, tc *handoffCase, change func(*handoffConfig)) (string, *handoffServer) {
	t.Helper()

	path := filepath.Join(t.TempDir(), SocketHandoff)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}
	}()

	cfg := handoffConfig{
		uid: workloadUID, key: testKey(),
		deadline: func(wait time.Duration) time.Time {
			if tc.late {
				return pastDeadline()
			}

			return futureDeadline().Add(wait)
		},
		peer: func(*net.UnixConn) (uint32, error) { return tc.uid, tc.peerErr },
		step: func() (handoffGrant, bool) { return testGrant(), tc.toolRun },
	}
	change(&cfg)

	srv, err := newHandoffServer(&cfg)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		conn, acceptErr := ln.AcceptUnix()
		if acceptErr != nil {
			return
		}

		srv.serve(conn)
	}()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err = conn.Write([]byte(tc.lines)); err != nil {
		t.Logf("write: %v", err)
	}

	// The peer sends nothing more: the helper reads the end of the input, or
	// waits for the deadline when the case asks for it.
	if !tc.late {
		if err = conn.CloseWrite(); err != nil {
			t.Logf("close the write side: %v", err)
		}
	}

	answer := readAnswer(t, conn)
	if err = conn.Close(); err != nil {
		t.Logf("close: %v", err)
	}

	<-done

	return answer, srv
}

// readAnswer reads the answer line of the helper. A refusal closes the
// connection with no answer: the line is then empty.
func readAnswer(t *testing.T, conn net.Conn) string {
	t.Helper()

	answer, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
		t.Logf("read the answer: %v", err)
	}

	return answer
}

// pastDeadline is a deadline that passed long ago: a read with it times out
// at once.
func pastDeadline() time.Time { return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC) }

// futureDeadline is a deadline far after any run of the tests: a read with
// it waits for the peer.
func futureDeadline() time.Time { return time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC) }

func keyLine() string { return hex.EncodeToString(testKey()) + "\n" }

// TestOperationHandoffSocket sends each hostile peer straight to the handoff
// server of the helper: another user, no peer credentials, a wrong key, a
// long line, no line before the deadline, an unknown request, and a request
// outside a step of the role tool.
func TestOperationHandoffSocket(t *testing.T) {
	t.Parallel()

	wrongKey := hex.EncodeToString(bytes.Repeat([]byte{0x01}, HandoffKeyBytes)) + "\n"

	tests := []handoffCase{
		{"valid peer in a tool step", workloadUID, nil, keyLine() + "credentials\n", true, false, "", true},
		{"another user", 10001, nil, keyLine() + "credentials\n", true, false, protocol.HelperDeniedPeer, false},
		{"root", 0, nil, keyLine() + "credentials\n", true, false, protocol.HelperDeniedPeer, false},
		{
			"no peer credentials", workloadUID, errNoPeerCred, keyLine() + "credentials\n", true, false,
			protocol.HelperDeniedPeerCred, false,
		},
		{"wrong key", workloadUID, nil, wrongKey + "credentials\n", true, false, protocol.HelperDeniedKey, false},
		{"short key", workloadUID, nil, "5a5a\ncredentials\n", true, false, protocol.HelperDeniedKey, false},
		{
			"key that is not hex", workloadUID, nil, strings.Repeat("zz", HandoffKeyBytes) + "\ncredentials\n", true,
			false, protocol.HelperDeniedKey, false,
		},
		{
			"long line", workloadUID, nil, strings.Repeat("a", MaxHandoffLine+1) + "\n", true, false,
			protocol.HelperDeniedRequest, false,
		},
		{
			"no line feed", workloadUID, nil, hex.EncodeToString(testKey()), true, false,
			protocol.HelperDeniedRequest, false,
		},
		{"no line before the deadline", workloadUID, nil, "", true, true, protocol.HelperDeniedDeadline, false},
		{
			"unknown request", workloadUID, nil, keyLine() + "token\n", true, false, protocol.HelperDeniedRequest,
			false,
		},
		{
			"no tool step", workloadUID, nil, keyLine() + "credentials\n", false, false, protocol.HelperDeniedStep,
			false,
		},
	}

	for i := range tests {
		tc := &tests[i]

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			answer, srv := exchange(t, tc)
			checkHandoffAnswer(t, tc, answer, srv)
		})
	}
}

// TestOperationHandoffRealPeer serves the handoff socket with the
// SO_PEERCRED check of the helper, not a stub: a peer with the user ID of the
// test gets the credentials only when that user ID is the workload user ID.
func TestOperationHandoffRealPeer(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the SO_PEERCRED check runs on Linux only")
	}

	self := ownUID(t)

	// The field uid of a case is the workload user ID of the server. The peer
	// is the test process.
	tests := []handoffCase{
		{"peer is the workload user", self, nil, keyLine() + "credentials\n", true, false, "", true},
		{
			"peer is another user", self + 1, nil, keyLine() + "credentials\n", true, false,
			protocol.HelperDeniedPeer, false,
		},
	}

	for i := range tests {
		tc := &tests[i]

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			answer, srv := exchangeWith(t, tc, func(c *handoffConfig) {
				c.uid = tc.uid
				c.peer = peerUID
			})
			checkHandoffAnswer(t, tc, answer, srv)
		})
	}
}

// ownUID returns the user ID of the test process, from the owner of a new
// file.
func ownUID(t *testing.T) uint32 {
	t.Helper()

	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no owner of the file")
	}

	return st.Uid
}

func checkHandoffAnswer(t *testing.T, tc *handoffCase, answer string, srv *handoffServer) {
	t.Helper()

	want := base64.StdEncoding.EncodeToString([]byte("token-of-the-step"))
	if got := strings.Contains(answer, want); got != tc.files {
		t.Fatalf("answer = %q, want credentials %t", answer, tc.files)
	}

	denials := srv.denials()

	if tc.want == "" {
		if len(denials) != 0 {
			t.Fatalf("denials = %+v, want none", denials)
		}

		return
	}

	if len(denials) != 1 || denials[0].Reason != tc.want || denials[0].Count != 1 {
		t.Fatalf("denials = %+v, want one %s", denials, tc.want)
	}
}

// TestOperationSecretsVolume proves that a supervisor that reports a secrets
// volume that is not in memory gets no handoff: the server ends with an error
// that wraps launcher.ErrSandbox (exit code 67), and a later request for
// credentials gets nothing.
func TestOperationSecretsVolumeHandoff(t *testing.T) {
	t.Parallel()

	report := handoffCase{"sandbox report", workloadUID, nil, keyLine() + "sandbox\n", true, false, "", false}

	answer, srv := exchange(t, &report)
	if answer != "" {
		t.Fatalf("answer to the sandbox report = %q, want none", answer)
	}

	if err := srv.result(); !errors.Is(err, launcher.ErrSandbox) || !errors.Is(err, ErrHandoffSandbox) {
		t.Fatalf("result = %v, want ErrHandoffSandbox", err)
	}

	if code := launcher.ExitSandbox; code != 67 {
		t.Fatalf("ExitSandbox = %d, want 67", code)
	}

	// The same server refuses a request for credentials after the report.
	path := filepath.Join(t.TempDir(), SocketHandoff)

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		conn, acceptErr := ln.AcceptUnix()
		if acceptErr == nil {
			srv.serve(conn)
		}
	}()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err = conn.Write([]byte(keyLine() + "credentials\n")); err != nil {
		t.Fatal(err)
	}

	again := readAnswer(t, conn)
	if err = errors.Join(conn.Close(), ln.Close()); err != nil {
		t.Fatal(err)
	}

	if again != "" {
		t.Fatalf("answer after the sandbox report = %q, want none", again)
	}
}

// TestOperationHandoffConfig proves that the server refuses a key of another
// length and a configuration with no checks.
func TestOperationHandoffConfig(t *testing.T) {
	t.Parallel()

	ok := handoffConfig{
		uid:      workloadUID,
		key:      testKey(),
		deadline: func(wait time.Duration) time.Time { return futureDeadline().Add(wait) },
		peer:     func(*net.UnixConn) (uint32, error) { return 0, nil },
		step:     func() (handoffGrant, bool) { return handoffGrant{files: nil}, false },
	}

	short, noPeer, noStep, noDeadline := ok, ok, ok, ok
	short.key = testKey()[:HandoffKeyBytes-1]
	noPeer.peer = nil
	noStep.step = nil
	noDeadline.deadline = nil

	for name, cfg := range map[string]handoffConfig{
		"short key": short, "no peer check": noPeer, "no step source": noStep, "no deadline": noDeadline,
	} {
		if _, err := newHandoffServer(&cfg); !errors.Is(err, errHandoffConfig) {
			t.Errorf("%s: newHandoffServer = %v, want errHandoffConfig", name, err)
		}
	}
}

// TestOperationStepCredentials runs two steps with credential files in the
// secrets volume and looks for the credential of the first in the second, and
// for any credential on the checkout volume.
func TestOperationStepCredentials(t *testing.T) {
	t.Parallel()

	id := cfIdentity(t)
	base := t.TempDir()
	secrets, checkout := filepath.Join(base, "secrets"), filepath.Join(base, "checkout")

	for _, d := range []string{secrets, checkout} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	root, err := os.OpenRoot(secrets)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()

	first := writeStepCredentials(t, id, secrets, "s-0", "token-of-step-one")

	if err = id.remove(root, "s-0"); err != nil {
		t.Fatalf("remove the directory of the first step: %v", err)
	}

	writeStepCredentials(t, id, secrets, "s-1", "token-of-step-two")

	if _, err = os.Lstat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credential of the first step after its end: %v, want it absent", err)
	}

	for _, dir := range []string{secrets, checkout} {
		if found := findContent(t, dir, "token-of-step-one"); found != "" {
			t.Fatalf("the credential of the first step is in %s", found)
		}
	}

	if found := findContent(t, checkout, "token-of-step"); found != "" {
		t.Fatalf("a credential is on the checkout volume: %s", found)
	}
}

func writeStepCredentials(t *testing.T, id stepIdentity, secrets, step, content string) string {
	t.Helper()

	sDir := filepath.Join(secrets, step)
	if err := os.Mkdir(sDir, 0o700); err != nil {
		t.Fatal(err)
	}

	lines, err := writeProfileFiles([]protocol.CredentialFile{cfFile("kubeconfig", "KUBECONFIG", []byte(content))},
		id, sDir)
	if err != nil || len(lines) != 1 {
		t.Fatalf("writeProfileFiles = %v, %v", lines, err)
	}

	return strings.TrimPrefix(lines[0], "KUBECONFIG=")
}

// findContent returns the path of a file under dir that holds want, or "".
func findContent(t *testing.T, dir, want string) string {
	t.Helper()

	var found string

	fsys := os.DirFS(dir)

	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, readErr := fs.ReadFile(fsys, path)
		if readErr != nil {
			return fmt.Errorf("read %s: %w", path, readErr)
		}

		if bytes.Contains(data, []byte(want)) {
			found = path
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return found
}
