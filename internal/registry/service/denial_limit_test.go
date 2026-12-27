package service_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// limiterEnv returns a service whose denial limiter reads *clock and tracks at
// most maxKeys keys, the audit store of its entries and the limiter.
func limiterEnv(t *testing.T, clock *time.Time, maxKeys int) (*service.Service, *memAudit, *denylimit.Limiter) {
	t.Helper()

	at := fixtureNow()
	aud := newMemAudit()
	ns := nsStub{acme: namespaceOf(acme, namespace.NewID(), at)}
	cfg := configAudit(newMemStore(), refBlobs{Store: nil, data: nil, gets: nil}, ns, at, auditSinks{
		aud: aud, logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	limiter := denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: maxKeys, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: func() time.Time { return *clock },
	})
	cfg.DenialLimiter = limiter

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, aud, limiter
}

// refuseRequest sends a read with a namespace name that ParseName refuses: a
// refusal in the installation scope with the reason invalid-request, before
// any store read.
func refuseRequest(t *testing.T, svc *service.Service) {
	t.Helper()

	repeatRefusal(t, svc, func(ctx context.Context, svc *service.Service) error {
		_, err := svc.ResolvePluginArchive(ctx, callerOf(subject), dlRequest("../Be ta"))

		return err
	}, 1)
}

// refuseUnknownNamespace sends a read of a namespace that does not exist: a
// refusal in the installation scope with the reason not-found.
func refuseUnknownNamespace(t *testing.T, svc *service.Service) {
	t.Helper()

	repeatRefusal(t, svc, func(ctx context.Context, svc *service.Service) error {
		_, err := svc.ResolvePluginArchive(ctx, callerOf(subject), dlRequest("nowhere"))

		return err
	}, 1)
}

// namespaceEntries returns a copy of the entries of the namespace audit logs.
func namespaceEntries(m *memAudit) []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]audit.Entry(nil), m.entries...)
}

// checkDenial checks that e is the denied entry of subject with reason.
func checkDenial(t *testing.T, e audit.Entry, reason string) {
	t.Helper()

	if e.Subject != subject || e.Reason != reason || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionRegistryRead) {
		t.Fatalf("denial entry = %+v, want a denied read of %s with the reason %q", e, subject, reason)
	}
}

// TestDenialLimiter_OverflowWritesOneEntry fills the one key of a limiter with
// MaxKeys 1, then sends a refusal of a new key. The first refusal writes its
// denial entry. The refusal beyond MaxKeys writes the one overflow entry of the
// window, with the subject denial-limiter and no entry of the caller. A third
// refusal beyond MaxKeys in the same window writes nothing. It fails when the
// overflow branch of the service is removed.
func TestDenialLimiter_OverflowWritesOneEntry(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	svc, aud, _ := limiterEnv(t, &clock, 1)

	refuseRequest(t, svc)
	refuseUnknownNamespace(t, svc)
	refuseUnknownNamespace(t, svc)

	got := aud.serverEntries()
	if len(got) != 2 {
		t.Fatalf("entries in the installation scope = %d, want 2: %+v", len(got), got)
	}

	checkDenial(t, got[0], "invalid-request")

	over := got[1]
	if over.Subject != "denial-limiter" || over.Outcome != audit.OutcomeDenied ||
		!strings.Contains(over.Reason, "too many principals in one window") {
		t.Fatalf("overflow entry = %+v, want the entry of the denial limiter", over)
	}

	if n := len(namespaceEntries(aud)); n != 0 {
		t.Fatalf("entries in the namespace = %d, want 0", n)
	}
}

// TestDenialLimiter_FlushWritesCount lets the window of a key end with a count
// of refusals that wrote no entry, then sends a refusal of another key. The
// refusal writes its denial entry, and the count goes out as a flush entry: in
// the installation scope for a key of the installation scope, and in the
// namespace for a key of a namespace that exists (a key of another adapter of
// the shared limiter). It fails when the flush of the service is removed.
func TestDenialLimiter_FlushWritesCount(t *testing.T) {
	t.Parallel()

	t.Run("a key of the installation scope", checkServerFlush)
	t.Run("a key of a namespace that exists", checkNamespaceFlush)
}

// flushReason is the reason of the flush entry of a count of 2.
const flushReason = "2 further refusals in the last window were not recorded one by one; " +
	"they can come from any channel"

// checkServerFlush lets the window of a key of the installation scope end with
// a count, and checks the flush entry in the installation scope.
func checkServerFlush(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	svc, aud, _ := limiterEnv(t, &clock, 0)

	for range 3 {
		refuseRequest(t, svc)
	}

	clock = clock.Add(2 * time.Minute)

	refuseUnknownNamespace(t, svc)

	got := aud.serverEntries()
	if len(got) != 3 {
		t.Fatalf("entries in the installation scope = %d, want 3: %+v", len(got), got)
	}

	checkDenial(t, got[0], "invalid-request")
	checkDenial(t, got[1], "not-found")

	flush := got[2]
	if flush.Subject != subject || flush.Reason != flushReason || flush.Channel != audit.ChannelAPI ||
		flush.Outcome != audit.OutcomeDenied ||
		flush.Object != "registry-service:invalid-request" {
		t.Fatalf("flush entry = %+v, want the count of %s with the reason %q", flush, subject, flushReason)
	}
}

// checkNamespaceFlush lets the window of a key of the namespace acme, written
// by another adapter of the shared limiter, end with a count, and checks the
// flush entry in the namespace.
func checkNamespaceFlush(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	svc, aud, limiter := limiterEnv(t, &clock, 0)

	key := denylimit.Key{
		Principal: "other", Action: string(identity.ActionRegistryRead), Kind: "http:plugin", Scope: "acme",
	}.ForJob("job-1")
	for range 3 {
		limiter.Allow(key)
	}

	clock = clock.Add(2 * time.Minute)

	refuseRequest(t, svc)

	got := aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d, want 1: %+v", len(got), got)
	}

	checkDenial(t, got[0], "invalid-request")

	inNS := namespaceEntries(aud)
	if len(inNS) != 1 {
		t.Fatalf("entries in the namespace = %d, want 1: %+v", len(inNS), inNS)
	}

	flush := inNS[0]
	if flush.Subject != "other" || flush.Reason != flushReason || flush.Channel != audit.ChannelAPI ||
		flush.Namespace != acme || flush.Object != "http:plugin" || flush.JobID != "job-1" {
		t.Fatalf(
			"flush entry = %+v, want the count of job-1 of other in %s with the reason %q",
			flush,
			acme,
			flushReason,
		)
	}
}

// TestEachJobHasItsOwnDenialEntry refuses the same read of a person, of two jobs
// that this person started and of the first job again. Each caller has an entry
// that names its job, so one job cannot hide the refusals of the person or of
// another job. The count of the held refusal names the job too.
//
// Removal test: make the key with no job, and only the first refusal has an entry.
func TestEachJobHasItsOwnDenialEntry(t *testing.T) {
	t.Parallel()

	clock := fixtureNow()
	svc, aud, _ := limiterEnv(t, &clock, 0)

	refuse := func(job string) {
		repeatRefusal(t, svc, func(ctx context.Context, svc *service.Service) error {
			c := callerOf(subject)
			c.Principal.JobID, c.By.JobID = job, job

			_, err := svc.ResolvePluginArchive(ctx, c, dlRequest("nowhere"))

			return err
		}, 1)
	}

	for _, job := range []string{"", "job-1", "job-2", "job-1"} {
		refuse(job)
	}

	clock = clock.Add(2 * time.Minute)

	refuse("job-3")

	entries := aud.serverEntries()

	jobs := make([]string, 0, len(entries))
	for i := range entries {
		jobs = append(jobs, entries[i].JobID)
	}

	slices.Sort(jobs)

	if want := []string{"", "job-1", "job-1", "job-2", "job-3"}; !slices.Equal(jobs, want) {
		t.Fatalf("jobs of the entries = %q, want %q", jobs, want)
	}
}
