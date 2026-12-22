//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// pgBinEnv names the directory of the PostgreSQL server binaries that the
	// failover step starts.
	pgBinEnv = "DUSTPAN_TEST_PG_BIN"
	// pgUser is the superuser of both servers of a pair. The servers listen on
	// the loopback only and trust it, so it has no password.
	pgUser = "dustpan"
	// pgStandbyName is the name that the primary knows its standby by.
	pgStandbyName = "standby"
	// pgCommandTimeout bounds one command of the PostgreSQL binaries.
	pgCommandTimeout = 2 * time.Minute
	// pgSyncWait bounds the wait for the standby to replicate synchronously.
	pgSyncWait = 30 * time.Second
	// pgPollEvery is the wait between two reads of the state of a server.
	pgPollEvery = 100 * time.Millisecond
	// pgFileMode is the mode of a file that the test writes to a data directory.
	pgFileMode = 0o600
	// pgServerAccount is the account that runs the servers when the test runs as
	// root, because PostgreSQL refuses to run as root.
	pgServerAccount = "postgres"
)

// PGPair is a PostgreSQL primary with one synchronous streaming standby. The
// test owns both servers, so it can stop one, promote the other and start the
// old primary again as a read-only server.
type PGPair struct {
	bin     string
	dir     string
	account *syscall.Credential
	primary *pgServer
	standby *pgServer

	// schema is the schema of the environment on the pair.
	schema string
	// proxies are the database proxies, one for each instance.
	proxies []*DBProxy
	// shared is the proxy of the connections of the test itself.
	shared *DBProxy
}

// pgServer is one server of a pair.
type pgServer struct {
	name string
	data string
	port int
}

// pgPairs maps a test to its pair, so that the environment of that test uses
// the pair as its database.
var pgPairs sync.Map //nolint:gochecknoglobals // Test registry, keyed by the test.

// pairOf returns the pair that the environment of tb uses, or nil.
func pairOf(tb testing.TB) *PGPair {
	tb.Helper()

	v, found := pgPairs.Load(tb)
	if !found {
		return nil
	}

	pair, ok := v.(*PGPair)
	if !ok {
		tb.Fatalf("the pair of the test is a %T", v)
	}

	return pair
}

// PGBinDir returns the directory that DUSTPAN_TEST_PG_BIN names, or "" when
// it is unset.
func PGBinDir() string {
	return strings.TrimSpace(os.Getenv(pgBinEnv))
}

// PGPairSkipReason returns the reason to skip a test that needs a PGPair.
func PGPairSkipReason() string {
	return "set " + pgBinEnv + " to the directory of the PostgreSQL server binaries (initdb, pg_ctl, pg_basebackup)"
}

// NewEnvWithPGPair starts a primary with a synchronous standby from the
// binaries in bin, and an environment as NewEnvWithRealTimeSignIn does on it.
// Each instance reaches the database through a proxy of its own, which stands
// for the DNS name of a managed service. The servers end with the test.
func NewEnvWithPGPair(ctx context.Context, tb testing.TB, cli Install, bin string) (*Env, *PGPair) {
	tb.Helper()

	pair := startPGPair(ctx, tb, bin)

	pgPairs.Store(tb, pair)
	tb.Cleanup(func() { pgPairs.Delete(tb) })

	env := NewEnvWithRealTimeSignIn(ctx, tb, cli, StorePostgres)
	pair.shared = env.dbProxy

	return env, pair
}

// startPGPair initializes and starts both servers, and waits until the
// standby replicates synchronously.
func startPGPair(ctx context.Context, tb testing.TB, bin string) *PGPair {
	tb.Helper()

	dir, err := os.MkdirTemp("", "dustpan-pgpair-")
	if err != nil {
		tb.Fatalf("create the directory of the database pair: %v", err)
	}

	tb.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			tb.Errorf("remove the directory of the database pair: %v", err)
		}
	})

	p := &PGPair{
		bin:     bin,
		dir:     dir,
		account: serverAccount(tb, dir),
		primary: &pgServer{name: "a", data: filepath.Join(dir, "a"), port: freePort(ctx, tb)},
		standby: &pgServer{name: "b", data: filepath.Join(dir, "b"), port: freePort(ctx, tb)},
		schema:  "",
		proxies: nil,
		shared:  nil,
	}

	tb.Cleanup(func() { p.stopAll(context.WithoutCancel(ctx), tb) })

	p.run(ctx, tb, "initdb", "--pgdata", p.primary.data, "--username", pgUser, "--auth", "trust",
		"--encoding", "UTF8", "--no-locale")
	// The primary gets the name of its synchronous standby only after the copy,
	// so the copy does not hold it: after its promotion the standby must not
	// wait for a standby of its own.
	p.start(ctx, tb, p.primary)
	p.run(ctx, tb, "pg_basebackup", "--pgdata", p.standby.data, "--checkpoint", "fast", "--write-recovery-conf",
		"--dbname", fmt.Sprintf("host=127.0.0.1 port=%d user=%s application_name=%s",
			p.primary.port, pgUser, pgStandbyName))
	p.start(ctx, tb, p.standby)
	p.setSynchronous(ctx, tb)

	return p
}

// StopPrimary stops the primary with no shutdown checkpoint, as a crash of
// its host does.
func (p *PGPair) StopPrimary(ctx context.Context, tb testing.TB) {
	tb.Helper()

	p.run(ctx, tb, "pg_ctl", "stop", "--pgdata", p.primary.data, "--mode", "immediate", "--wait")
}

// Promote makes the standby the primary, and points each proxy at it.
func (p *PGPair) Promote(ctx context.Context, tb testing.TB) {
	tb.Helper()

	p.run(ctx, tb, "pg_ctl", "promote", "--pgdata", p.standby.data, "--wait")

	p.primary, p.standby = p.standby, p.primary

	p.shared.Retarget(tb, p.urlOf(p.primary))

	for i := range p.proxies {
		p.PointAtPrimary(tb, i)
	}
}

// StartOldPrimary starts the old primary again as a hot standby with no
// primary to follow: a server that answers and refuses each write.
func (p *PGPair) StartOldPrimary(ctx context.Context, tb testing.TB) {
	tb.Helper()

	signal := filepath.Join(p.standby.data, "standby.signal")
	if err := os.WriteFile(signal, nil, pgFileMode); err != nil {
		tb.Fatalf("mark the old primary as a standby: %v", err)
	}

	if p.account != nil {
		if err := os.Chown(signal, int(p.account.Uid), int(p.account.Gid)); err != nil {
			tb.Fatalf("give %s to the account of the server: %v", signal, err)
		}
	}

	p.start(ctx, tb, p.standby)
}

// OldPrimaryURL returns the URL of the server that was the primary before
// Promote.
func (p *PGPair) OldPrimaryURL() string {
	return p.urlOf(p.standby)
}

// PointAtPrimary points the proxy of instance i at the primary, for its new
// connections.
func (p *PGPair) PointAtPrimary(tb testing.TB, i int) {
	tb.Helper()

	p.proxies[i].Retarget(tb, p.urlOf(p.primary))
}

// PointAtOldPrimary points the proxy of instance i at the old primary, and
// closes the open connections, so that each connection of the instance
// reaches the old primary.
func (p *PGPair) PointAtOldPrimary(tb testing.TB, i int) {
	tb.Helper()

	p.proxies[i].Retarget(tb, p.urlOf(p.standby))
	p.proxies[i].DropConns()
}

// Hold makes the proxy of each instance forward no byte and close nothing.
func (p *PGPair) Hold() {
	for _, proxy := range p.proxies {
		proxy.Hold()
	}
}

// Release ends Hold.
func (p *PGPair) Release() {
	for _, proxy := range p.proxies {
		proxy.Release()
	}
}

// setSynchronous makes the primary wait for the standby at each commit, in
// the running primary only, and waits until the standby counts as
// synchronous.
func (p *PGPair) setSynchronous(ctx context.Context, tb testing.TB) {
	tb.Helper()

	conn, err := pgx.Connect(ctx, p.urlOf(p.primary))
	if err != nil {
		tb.Fatalf("connect to the primary: %v", err)
	}

	defer func() {
		if err := conn.Close(ctx); err != nil {
			tb.Errorf("close the connection to the primary: %v", err)
		}
	}()

	for _, statement := range []string{
		"ALTER SYSTEM SET synchronous_standby_names = '" + pgStandbyName + "'",
		"SELECT pg_reload_conf()",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			tb.Fatalf("make the standby synchronous: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, pgSyncWait)
	defer cancel()

	for {
		var state string

		err := conn.QueryRow(ctx, "SELECT COALESCE(max(sync_state), '') FROM pg_stat_replication").Scan(&state)
		if err == nil && state == "sync" {
			return
		}

		select {
		case <-ctx.Done():
			tb.Fatalf("the standby reads %q (%v), want sync", state, err)
		case <-time.After(pgPollEvery):
		}
	}
}

// newSchema creates the schema of the environment on the primary and returns
// its URL. No cleanup drops it: the data directories go away with the test.
func (p *PGPair) newSchema(ctx context.Context, tb testing.TB) string {
	tb.Helper()

	p.schema = randomSchema(tb)
	createSchema(ctx, tb, p.urlOf(p.primary), p.schema)

	return schemaURL(tb, p.urlOf(p.primary), p.schema)
}

// proxyEachInstance gives each instance of cluster a database proxy of its own
// when the environment of tb runs on a pair.
func proxyEachInstance(ctx context.Context, tb testing.TB, cluster *HACluster) {
	tb.Helper()

	if pair := pairOf(tb); pair != nil {
		pair.proxyEach(ctx, tb, cluster)
	}
}

// proxyEach starts one database proxy for each instance of cluster and makes
// the instance use it.
func (p *PGPair) proxyEach(ctx context.Context, tb testing.TB, cluster *HACluster) {
	tb.Helper()

	direct := schemaURL(tb, p.urlOf(p.primary), p.schema)

	for _, inst := range cluster.instances {
		proxy, proxied := startDBProxy(ctx, tb, direct)

		p.proxies = append(p.proxies, proxy)
		inst.dbURL = proxied
	}
}

// urlOf returns the URL of server s.
func (p *PGPair) urlOf(s *pgServer) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.User(pgUser),
		Host:     net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port)),
		Path:     "/postgres",
		RawQuery: "sslmode=disable",
	}

	return u.String()
}

// start starts server s and waits until it answers.
func (p *PGPair) start(ctx context.Context, tb testing.TB, s *pgServer) {
	tb.Helper()

	options := fmt.Sprintf(
		"-c port=%d -c listen_addresses=127.0.0.1 -c unix_socket_directories= -c max_connections=200",
		s.port,
	)

	p.run(ctx, tb, "pg_ctl", "start", "--pgdata", s.data, "--log", filepath.Join(p.dir, s.name+".log"),
		"--options", options, "--wait")
}

// stopAll stops both servers. A server that is down already is no failure.
func (p *PGPair) stopAll(ctx context.Context, tb testing.TB) {
	tb.Helper()

	ctx, cancel := context.WithTimeout(ctx, pgCommandTimeout)
	defer cancel()

	for _, s := range []*pgServer{p.primary, p.standby} {
		if _, err := os.Stat(filepath.Join(s.data, "postmaster.pid")); err != nil {
			continue
		}

		out, err := p.command(ctx, "pg_ctl", "stop", "--pgdata", s.data, "--mode", "immediate").CombinedOutput()
		if err != nil {
			tb.Errorf("stop the server %s: %v\n%s", s.name, err, out)
		}

		if tb.Failed() {
			if log, err := os.ReadFile(filepath.Join(p.dir, s.name+".log")); err == nil {
				tb.Logf("log of the server %s:\n%s", s.name, log)
			}
		}
	}
}

// run runs one of the PostgreSQL binaries and fails the test when it fails.
func (p *PGPair) run(ctx context.Context, tb testing.TB, name string, args ...string) {
	tb.Helper()

	ctx, cancel := context.WithTimeout(ctx, pgCommandTimeout)
	defer cancel()

	if out, err := p.command(ctx, name, args...).CombinedOutput(); err != nil {
		tb.Fatalf("%s: %v\n%s", name, err, out)
	}
}

// command returns the command of one of the PostgreSQL binaries. It runs as
// the account of the servers, in their directory, with a short environment.
func (p *PGPair) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	//nolint:gosec // The operator of the test names the directory; the arguments are fixed.
	cmd := exec.CommandContext(ctx, filepath.Join(p.bin, name), args...)
	cmd.Dir = p.dir
	cmd.Env = []string{"PATH=" + p.bin, "LC_ALL=C", "HOME=" + p.dir}
	// pg_ctl leaves the server running with the output of the command open.
	cmd.WaitDelay = stepLogWaitDelay

	if p.account != nil {
		//nolint:exhaustruct_v5 // Only the account changes.
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: p.account}
	}

	return cmd
}

// serverAccount returns the account that runs the servers, and gives it dir.
// It is nil, the account of the test, unless the test runs as root.
func serverAccount(tb testing.TB, dir string) *syscall.Credential {
	tb.Helper()

	if os.Geteuid() != 0 {
		return nil
	}

	account, err := user.Lookup(pgServerAccount)
	if err != nil {
		tb.Fatalf("PostgreSQL refuses to run as root, and there is no other account for it: %v", err)
	}

	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)

	if uidErr != nil || gidErr != nil {
		tb.Fatalf("the account %s has the IDs %q and %q", pgServerAccount, account.Uid, account.Gid)
	}

	if err := os.Chown(dir, int(uid), int(gid)); err != nil {
		tb.Fatalf("give the directory of the database pair to %s: %v", pgServerAccount, err)
	}

	//nolint:exhaustruct_v5 // The account needs no other group.
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
}

// freePort returns a loopback port that no process listens on.
func freePort(ctx context.Context, tb testing.TB) int {
	tb.Helper()

	//nolint:exhaustruct_v5 // The probe listens with defaults.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("find a free port: %v", err)
	}

	defer func() {
		if err := listener.Close(); err != nil {
			tb.Errorf("release the free port: %v", err)
		}
	}()

	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		tb.Fatalf("the listener has the address %v", listener.Addr())
	}

	return addr.Port
}
