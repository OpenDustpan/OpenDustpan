package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// spoolsBusyReason is the fixed reason of the entry of a download over the
// spool bound. It names the setting.
const spoolsBusyReason = "plugin download capacity is in use (max-plugin-spools)"

// spoolEnv returns a download test environment whose service allows max open
// spools, whose denial limiter reads *clock, and whose blob store counts its
// calls. The archive streamData is seeded.
func spoolEnv(t *testing.T, maxSpools int, clock *time.Time) (*dlEnv, *blobfault.Store) {
	t.Helper()

	// One principal holds every slot in these tests: the bound of a principal
	// is far above the server-wide bound.
	return spoolEnvPer(t, maxSpools, 1<<20, clock)
}

// spoolEnvPer is spoolEnv with a bound of perPrincipal open spools for each
// principal.
func spoolEnvPer(t *testing.T, maxSpools, perPrincipal int, clock *time.Time) (*dlEnv, *blobfault.Store) {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	counted, err := blobfault.New(dir)
	if err != nil {
		t.Fatalf("blobfault: %v", err)
	}

	mem := newMemStore()
	store := &dlStore{memStore: mem, gets: atomic.Int32{}, ignoreKind: false}
	now := fixtureNow()

	ids := map[namespace.Name]namespace.ID{}
	ns := nsStub{}

	for _, name := range []namespace.Name{acme, beta} {
		ids[name] = namespace.NewID()
		ns[name] = namespaceOf(name, ids[name], now)
	}

	aud := newMemAudit()
	logs := &bytes.Buffer{}
	failures := new(int)

	cfg := configAudit(mem, counted, ns, now, auditSinks{
		aud: aud, logger: slog.New(slog.NewTextHandler(logs, nil)), onFail: func() { *failures++ },
	})
	cfg.Store = store
	cfg.Authorizer = testAuthz{deny: nil}
	cfg.MaxPluginSpools = maxSpools
	cfg.MaxPluginSpoolsPerPrincipal = perPrincipal
	cfg.DenialLimiter = denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: func() time.Time { return *clock },
	})

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	e := &dlEnv{
		env: &env{
			svc: svc, store: mem, blobs: counted, ids: ids, caller: callerOf(subject), now: now, aud: aud,
			logs: logs, failures: failures,
		},
		store:   store,
		raw:     dir,
		nsReads: new(atomic.Int32),
	}

	dlSeed(t, e, registry.KindPlugin, streamData())

	return e, counted
}

// holdSpools opens n downloads and keeps them open until the test ends.
func holdSpools(t *testing.T, e *dlEnv, n int) []*service.PluginArchive {
	t.Helper()

	held := make([]*service.PluginArchive, 0, n)

	for i := range n {
		got, err := dlOpen(t, e, dlRequest(acme))
		if err != nil {
			t.Fatalf("download %d of %d: %v", i+1, n, err)
		}

		t.Cleanup(func() { closeQuietly(got) })

		held = append(held, got)
	}

	return held
}

// spoolDenials returns the entries of the installation scope with the reason
// of a download over the spool bound, also those that carry a count.
func spoolDenials(aud *memAudit) []audit.Entry {
	var out []audit.Entry

	all := aud.serverEntries()
	for i := range all {
		if strings.HasPrefix(all[i].Reason, spoolsBusyReason) {
			out = append(out, all[i])
		}
	}

	return out
}

// TestPluginDownload_SpoolBound checks the server-wide bound of the open
// download spools. Each case fails when its guard is removed: the acquire in
// spoolChecked (the refusal before the blob store), the entry through the
// denial limiter, the release in the Close of the spool, the release on a
// refusal, and the default of a bound of 0.
func TestPluginDownload_SpoolBound(t *testing.T) {
	t.Parallel()

	t.Run("guard: a download over the bound is refused before the blob store", testSpoolBusyBeforeBlob)
	t.Run("denial entry: the refusal writes its entry through the denial limiter", testSpoolBusyLimited)
	t.Run("guard: a closed stream frees its slot", testSpoolCloseFrees)
	t.Run("guard: a canceled request frees its slot", testSpoolCancelFrees)
	t.Run("guard: a refused download frees its slot", testSpoolRefusalFrees)
	t.Run("a bound of 0 means the default", testSpoolDefault)
	t.Run("guard: a negative bound is refused", testSpoolNegative)
	t.Run("guard: one principal cannot hold more than its share of slots", testSpoolPerPrincipal)
	t.Run("guard: a closed spool frees the share of its principal", testSpoolPerPrincipalFrees)
	t.Run("a share of 0 means the default", testSpoolPerPrincipalDefault)
	t.Run("guard: a negative share is refused", testSpoolPerPrincipalNegative)
}

func testSpoolBusyBeforeBlob(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, counted := spoolEnv(t, 2, &clock)
	holdSpools(t, e, 2)

	gets := counted.Calls("Get")

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the bound = %v, want ErrSpoolsBusy", err)
	}

	if n := counted.Calls("Get") - gets; n != 0 {
		t.Fatalf("blob reads of the refused download = %d, want 0", n)
	}

	denials := spoolDenials(e.aud)
	if len(denials) != 1 {
		t.Fatalf("spool denial entries = %d, want 1: %+v", len(denials), e.aud.serverEntries())
	}

	en := denials[0]
	if en.Outcome != audit.OutcomeDenied || en.Subject != subject ||
		en.Action != string(identity.ActionRegistryRead) || en.Namespace != audit.ServerScope ||
		dlChange(en, "registry.namespace") != acme.String() || dlChange(en, "registry.plugin") != dlName {
		t.Fatalf("spool denial entry = %+v", en)
	}

	// The two held downloads wrote their success entries in the namespace, and
	// the refusal wrote none there.
	inNS := dlEntries(e)
	for i := range inNS {
		if inNS[i].Outcome != audit.OutcomeSuccess {
			t.Fatalf("namespace entry = %+v, want only success entries", inNS[i])
		}
	}
}

func testSpoolBusyLimited(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 1, &clock)
	holdSpools(t, e, 1)

	for range 3 {
		if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, registry.ErrSpoolsBusy) {
			t.Fatalf("download over the bound = %v, want ErrSpoolsBusy", err)
		}
	}

	// The first refusal of the key writes the entry; the next two in the window
	// write nothing.
	if n := len(spoolDenials(e.aud)); n != 1 {
		t.Fatalf("spool denial entries in one window = %d, want 1", n)
	}

	clock = clock.Add(2 * time.Minute)

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the bound = %v, want ErrSpoolsBusy", err)
	}

	// The next entry carries the count of the refusals that wrote nothing.
	var counted bool

	all := e.aud.serverEntries()
	for i := range all {
		if strings.Contains(all[i].Reason, "2 further refusals") {
			counted = true
		}
	}

	if !counted {
		t.Fatalf("no entry carries the count of 2 refusals: %+v", e.aud.serverEntries())
	}
}

func testSpoolCloseFrees(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 1, &clock)
	held := holdSpools(t, e, 1)

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the bound = %v, want ErrSpoolsBusy", err)
	}

	if err := held[0].Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// A second close frees nothing more.
	if err := held[0].Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}

	holdSpools(t, e, 1)

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the bound after a double close = %v, want ErrSpoolsBusy", err)
	}
}

func testSpoolCancelFrees(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 1, &clock)

	ref, err := e.svc.ResolvePluginArchive(t.Context(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := e.svc.StreamPluginArchive(ctx, e.caller, ref)

	dlNoBytes(t, got)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled stream = %v, want context.Canceled", err)
	}

	holdSpools(t, e, 1)
}

func testSpoolRefusalFrees(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 1, &clock)

	// A blob that fails its checksum takes the slot, and the refusal frees it.
	sum := hashOf(streamData())
	dlDropBlob(t, e, acme, sum)
	dlPutBlob(t, e, acme, sum, bytes.Repeat([]byte{'x'}, len(streamData())))

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("download of a damaged blob = %v, want ErrIntegrity", err)
	}

	dlDropBlob(t, e, acme, sum)
	dlPutBlob(t, e, acme, sum, streamData())

	holdSpools(t, e, 1)
}

func testSpoolDefault(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 0, &clock)
	holdSpools(t, e, service.DefaultMaxPluginSpools)

	if service.DefaultMaxPluginSpools != 8 {
		t.Fatalf("DefaultMaxPluginSpools = %d, want 8", service.DefaultMaxPluginSpools)
	}

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the default bound = %v, want ErrSpoolsBusy", err)
	}
}

func testSpoolNegative(t *testing.T) {
	t.Parallel()

	for _, n := range []int{-1, -1 << 30} {
		at := fixtureNow()
		cfg := configAudit(newMemStore(), refBlobs{Store: nil, data: nil, gets: nil}, nsStub{}, at, auditSinks{
			aud: newMemAudit(), logger: slog.New(slog.DiscardHandler), onFail: func() {},
		})
		cfg.MaxPluginSpools = n

		if _, err := service.New(cfg); err == nil || !strings.Contains(err.Error(), "--max-plugin-spools") {
			t.Fatalf("new with MaxPluginSpools %d = %v, want a refusal that names the setting", n, err)
		}
	}
}

// spoolPrincipalBusyReason is the fixed reason of the entry of a download over
// the bound of one principal. It names the setting.
const spoolPrincipalBusyReason = "plugin download limit of the principal is in use (max-plugin-spools-per-principal)"

// dlOpenAs opens a download for the caller of subject.
func dlOpenAs(t *testing.T, e *dlEnv, who string) (*service.PluginArchive, error) {
	t.Helper()

	caller := callerOf(who)

	ref, err := e.svc.ResolvePluginArchive(t.Context(), caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve for %s: %v", who, err)
	}

	got, err := e.svc.StreamPluginArchive(t.Context(), caller, ref)
	if err != nil {
		return nil, fmt.Errorf("stream: %w", err)
	}

	return got, nil
}

func testSpoolPerPrincipal(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, counted := spoolEnvPer(t, 4, 2, &clock)

	for range 2 {
		got, err := dlOpenAs(t, e, "greedy")
		if err != nil {
			t.Fatalf("download within the share: %v", err)
		}

		t.Cleanup(func() { closeQuietly(got) })
	}

	gets := counted.Calls("Get")

	got, err := dlOpenAs(t, e, "greedy")

	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the share = %v, want ErrSpoolsBusy", err)
	}

	if n := counted.Calls("Get") - gets; n != 0 {
		t.Fatalf("blob reads of the refused download = %d, want 0", n)
	}

	checkPrincipalDenial(t, e)

	// The other principals keep the two free slots.
	for _, who := range []string{"other-a", "other-b"} {
		other, err := dlOpenAs(t, e, who)
		if err != nil {
			t.Fatalf("download of %s while another principal holds its share: %v", who, err)
		}

		t.Cleanup(func() { closeQuietly(other) })
	}

	// The server-wide bound still holds.
	if _, err := dlOpenAs(t, e, "other-c"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the server-wide bound = %v, want ErrSpoolsBusy", err)
	}
}

func testSpoolPerPrincipalFrees(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	e, _ := spoolEnvPer(t, 4, 1, &clock)

	first, err := dlOpenAs(t, e, "greedy")
	if err != nil {
		t.Fatalf("first download: %v", err)
	}

	if _, err = dlOpenAs(t, e, "greedy"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("second download = %v, want ErrSpoolsBusy", err)
	}

	if err = first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// A second close frees nothing more.
	if err = first.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}

	again, err := dlOpenAs(t, e, "greedy")
	if err != nil {
		t.Fatalf("download after the close: %v", err)
	}

	t.Cleanup(func() { closeQuietly(again) })

	if _, err = dlOpenAs(t, e, "greedy"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download after a double close = %v, want ErrSpoolsBusy", err)
	}
}

func testSpoolPerPrincipalDefault(t *testing.T) {
	t.Parallel()

	if service.DefaultMaxPluginSpoolsPerPrincipal != 2 {
		t.Fatalf("DefaultMaxPluginSpoolsPerPrincipal = %d, want 2", service.DefaultMaxPluginSpoolsPerPrincipal)
	}

	clock := fixtureNow()
	e, _ := spoolEnvPer(t, 8, 0, &clock)

	for range service.DefaultMaxPluginSpoolsPerPrincipal {
		got, err := dlOpenAs(t, e, "greedy")
		if err != nil {
			t.Fatalf("download within the default share: %v", err)
		}

		t.Cleanup(func() { closeQuietly(got) })
	}

	if _, err := dlOpenAs(t, e, "greedy"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("download over the default share = %v, want ErrSpoolsBusy", err)
	}
}

func testSpoolPerPrincipalNegative(t *testing.T) {
	t.Parallel()

	at := fixtureNow()
	cfg := configAudit(newMemStore(), refBlobs{Store: nil, data: nil, gets: nil}, nsStub{}, at, auditSinks{
		aud: newMemAudit(), logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	cfg.MaxPluginSpoolsPerPrincipal = -1

	if _, err := service.New(cfg); err == nil || !strings.Contains(err.Error(), "--max-plugin-spools-per-principal") {
		t.Fatalf("new with a negative share = %v, want a refusal that names the setting", err)
	}
}

// checkPrincipalDenial checks that the entries of the installation scope hold
// the denial of the share of the principal "greedy".
func checkPrincipalDenial(t *testing.T, e *dlEnv) {
	t.Helper()

	all := e.aud.serverEntries()
	for i := range all {
		if strings.HasPrefix(all[i].Reason, spoolPrincipalBusyReason) && all[i].Subject == "greedy" &&
			all[i].Outcome == audit.OutcomeDenied {
			return
		}
	}

	t.Fatalf("no denial entry for the share of the principal: %+v", all)
}

// TestSpoolGate checks the gate of the open spools alone, as if every check in
// front of it failed. Each case fails when its guard is removed.
func TestSpoolGate(t *testing.T) {
	t.Parallel()

	t.Run("guard: a principal with no name is refused", testGateNoPrincipal)
	t.Run("guard: the share of a principal holds", testGateShare)
	t.Run("guard: a download with no principal counts against the server-wide bound", testGateUnowned)
	t.Run("guard: a release frees the share once", testGateReleaseShareOnce)
	t.Run("guard: a release frees the server-wide slot once", testGateReleaseSlotOnce)
	t.Run("a share above the server-wide bound has no more effect", testGateHugeShare)
}

func testGateNoPrincipal(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(4, 1)

	for range 3 {
		release, reason, err := g.AcquireFor("")
		if !errors.Is(err, identity.ErrUnauthenticated) || release != nil ||
			reason != "plugin download has no principal" {
			t.Fatalf("acquire with no principal = %v %q, want ErrUnauthenticated", err, reason)
		}
	}

	// The refusals took no slot.
	for i := range 4 {
		if _, _, err := g.AcquireFor(fmt.Sprintf("p%d", i)); err != nil {
			t.Fatalf("acquire %d after the refusals: %v", i, err)
		}
	}
}

func testGateShare(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(4, 2)

	for range 2 {
		if _, _, err := g.AcquireFor("greedy"); err != nil {
			t.Fatalf("acquire within the share: %v", err)
		}
	}

	if _, reason, err := g.AcquireFor("greedy"); !errors.Is(err, registry.ErrSpoolsBusy) ||
		reason != spoolPrincipalBusyReason {
		t.Fatalf("acquire over the share = %v %q, want the share refusal", err, reason)
	}
}

func testGateUnowned(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(2, 1)

	if _, _, err := g.AcquireUnowned(); err != nil {
		t.Fatalf("first unowned acquire: %v", err)
	}

	if _, _, err := g.AcquireUnowned(); err != nil {
		t.Fatalf("second unowned acquire: %v", err)
	}

	if _, reason, err := g.AcquireFor("p"); !errors.Is(err, registry.ErrSpoolsBusy) || reason != spoolsBusyReason {
		t.Fatalf("acquire over the server-wide bound = %v %q, want the server-wide refusal", err, reason)
	}
}

func testGateReleaseShareOnce(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(4, 1)

	release, _, err := g.AcquireFor("p")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	release()
	release()

	if _, _, err = g.AcquireFor("p"); err != nil {
		t.Fatalf("acquire after the release: %v", err)
	}

	if _, _, err = g.AcquireFor("p"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("acquire after a double release = %v, want ErrSpoolsBusy", err)
	}
}

func testGateReleaseSlotOnce(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(1, 1<<20)

	release, _, err := g.AcquireFor("p")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	release()
	release()

	if _, _, err = g.AcquireFor("q"); err != nil {
		t.Fatalf("acquire after the release: %v", err)
	}

	if _, _, err = g.AcquireFor("r"); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("acquire after a double release = %v, want ErrSpoolsBusy", err)
	}
}

func testGateHugeShare(t *testing.T) {
	t.Parallel()

	g := service.NewSpoolGateForTest(2, 1<<62)

	for range 2 {
		if _, _, err := g.AcquireFor("p"); err != nil {
			t.Fatalf("acquire within the bound: %v", err)
		}
	}

	if _, reason, err := g.AcquireFor("p"); !errors.Is(err, registry.ErrSpoolsBusy) || reason != spoolsBusyReason {
		t.Fatalf("acquire over the bound = %v %q, want the server-wide refusal", err, reason)
	}
}
