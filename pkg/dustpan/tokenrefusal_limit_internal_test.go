package dustpan

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// limitRig is a refusal rig whose limiter uses the clock now.
type limitRig struct {
	refusalRig

	now *time.Time
}

func newLimitRig(store *recordingServerStore) limitRig {
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	r := limitRig{refusalRig: newRefusalRig(nil, store), now: &now}
	r.decorator.queue = newRefusalQueue(denylimit.New(denylimit.Config{
		Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: func() time.Time { return *r.now },
	}))

	return r
}

// refuse sends one refusal from addr.
func (r limitRig) refuse(t *testing.T, addr string, reason accesstoken.Reason, tokenID string) {
	t.Helper()

	d := r.decorator
	d.next = answerAuthenticator{err: &accesstoken.RefusalError{Reason: reason, TokenID: tokenID}}

	ctx := clientip.WithAddr(t.Context(), netip.MustParseAddr(addr))
	if _, err := d.AuthenticateToken(ctx, guess()); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated: the limit never changes the answer", err)
	}

	d.queue.wait(t.Context())
}

// nextWindow moves the clock past the window of each key.
func (r limitRig) nextWindow() { *r.now = r.now.Add(denylimit.DefaultWindow + time.Second) }

// wantReasons checks the subject, the source and the reason of each entry.
func (r limitRig) wantReasons(t *testing.T, want ...string) {
	t.Helper()

	entries := r.got()
	got := make([]string, 0, len(entries))

	for i := range entries {
		e := &entries[i]
		got = append(got, e.Subject+"|"+e.SourceIP+"|"+e.Reason)

		if err := e.Validate(); err != nil {
			t.Errorf("entry %d does not validate: %v", i, err)
		}
	}

	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// refusalCount matches the count in the reason of an entry.
var refusalCount = regexp.MustCompile(`(\d+) (?:further )?refusals`)

// standsFor returns the number of refusals that entries stand for. An entry of a
// request stands for its own refusal too, and it has the source address or a
// network. An entry of a count stands for the count only.
func standsFor(t *testing.T, entries []audit.Entry) int {
	t.Helper()

	total := 0

	for i := range entries {
		reason := entries[i].Reason
		if m := refusalCount.FindStringSubmatch(reason); m != nil {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				t.Fatal(err)
			}

			total += n
		}

		if !strings.Contains(reason, "were not recorded one by one") {
			total++
		}
	}

	return total
}

// TestRefusalLimitCountsRepeats proves that repeated refusals of one client
// write one entry for each window, and that the entry says how many refusals
// it stands for.
func TestRefusalLimitCountsRepeats(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(nil))
	for range 50 {
		r.refuse(t, "192.0.2.9", accesstoken.ReasonUnknown, "")
	}

	r.nextWindow()
	r.refuse(t, "192.0.2.9", accesstoken.ReasonUnknown, "")

	r.wantReasons(t,
		"token:unknown|192.0.2.9|unknown token",
		"token:unknown|192.0.2.9|unknown token; 49 further refusals since the last entry",
	)
}

// TestRefusalLimitCountsAQuietKey proves that the count of a client that
// stopped goes out with the next refusal of another client.
func TestRefusalLimitCountsAQuietKey(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(nil))
	for range 3 {
		r.refuse(t, "192.0.2.9", accesstoken.ReasonUnknown, "")
		r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, "tok-1")
	}

	r.nextWindow()
	r.refuse(t, "2001:db8::1", accesstoken.ReasonExpired, "tok-2")

	entries := r.got()
	if len(entries) != 5 {
		t.Fatalf("%d entries, want 5: %+v", len(entries), entries)
	}

	if got := standsFor(t, entries); got != 7 {
		t.Fatalf("the entries stand for %d refusals, want 7", got)
	}

	const count = "; 2 further refusals in the last window were not recorded one by one; client 192.0.2.9"

	texts := entries[2].Subject + entries[2].Reason + entries[3].Subject + entries[3].Reason
	for _, want := range []string{"token:unknownunknown token" + count, "token:tok-1revoked" + count} {
		if !strings.Contains(texts, want) {
			t.Errorf("the entries of the counts %q hold no %q", texts, want)
		}
	}
}

// TestRefusalLimitNeverHidesAStoredToken proves that guesses of the same client,
// or of more clients than the limiter has room for, never hide the refusal of a
// stored token, and that a second token, client or reason has its own entry.
func TestRefusalLimitNeverHidesAStoredToken(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(nil))
	for i := range 3000 {
		r.refuse(t, fmt.Sprintf("10.%d.%d.1", i/256, i%256), accesstoken.ReasonUnknown, "")
	}

	for range 100 {
		r.refuse(t, "192.0.2.9", accesstoken.ReasonUnknown, "")
	}

	before := len(r.got())

	r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, "tok-1")
	r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, "tok-2")
	r.refuse(t, "192.0.2.9", accesstoken.ReasonExpired, "tok-1")
	r.refuse(t, "198.51.100.7", accesstoken.ReasonRevoked, "tok-1")

	entries := r.got()[before:]
	if len(entries) != 4 {
		t.Fatalf("%d entries of the stored tokens, want 4", len(entries))
	}

	for i := range entries {
		if entries[i].TokenID == "" || entries[i].SourceIP == "" {
			t.Errorf("entry %d names no token or no source: %+v", i, entries[i])
		}
	}
}

// TestRefusalLimitGroupsTheClientsOfOneToken proves that a stored token that
// more clients use than one principal has keys for gets one count for the rest.
// That entry names the token and no client.
func TestRefusalLimitGroupsTheClientsOfOneToken(t *testing.T) {
	t.Parallel()

	const extra = 6

	r := newLimitRig(newRecordingStore(nil))
	for i := range denylimit.DefaultMaxKeysPerPrincipal + extra {
		r.refuse(t, fmt.Sprintf("192.0.2.%d", i+1), accesstoken.ReasonRevoked, "tok-1")
	}

	before := len(r.got())

	r.nextWindow()
	r.decorator.flush(t.Context())

	entries := r.got()
	if got := standsFor(t, entries); got != denylimit.DefaultMaxKeysPerPrincipal+extra {
		t.Errorf("the entries stand for %d refusals, want %d", got, denylimit.DefaultMaxKeysPerPrincipal+extra)
	}

	if len(entries) != before+1 {
		t.Fatalf("the flush wrote %d entries, want 1", len(entries)-before)
	}

	last := entries[before]
	if last.Subject != "token:tok-1" || last.TokenID != "tok-1" || last.SourceIP != "" ||
		!strings.HasSuffix(last.Reason, "in the last window were not recorded one by one") {
		t.Errorf("the entry of the rest = %q from %q: %q", last.Subject, last.SourceIP, last.Reason)
	}
}

// TestRefusalLimitBoundsAFloodOfClients proves that a flood from many networks
// writes a bounded number of entries and that no refusal leaves the count.
func TestRefusalLimitBoundsAFloodOfClients(t *testing.T) {
	t.Parallel()

	const flood = 20000

	r := newLimitRig(newRecordingStore(nil))
	for i := range flood {
		r.refuse(t, fmt.Sprintf("10.%d.%d.%d", i%200, i/200%256, i%7+1), accesstoken.ReasonUnknown, "")
	}

	// One entry of the overflow aggregate comes on top of the client keys.
	if n := len(r.got()); n > denylimit.DefaultMaxClientKeys+1 {
		t.Fatalf("%d entries for %d refusals, want at most %d", n, flood, denylimit.DefaultMaxClientKeys+1)
	}

	r.decorator.flush(t.Context())

	if got := standsFor(t, r.got()); got != flood {
		t.Fatalf("the entries stand for %d refusals, want %d", got, flood)
	}
}

// TestRefusalLimitGroupsAnIPv6Client proves that a client cannot open a key for
// each address of its /64.
func TestRefusalLimitGroupsAnIPv6Client(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(nil))
	for i := range 100 {
		r.refuse(t, fmt.Sprintf("2001:db8:1:2::%x", i+1), accesstoken.ReasonUnknown, "")
	}

	r.decorator.flush(t.Context())

	r.wantReasons(t,
		"token:unknown|2001:db8:1:2::1|unknown token",
		"token:unknown||unknown token; 99 further refusals in the last window were not recorded one by one; "+
			"client 2001:db8:1:2::/64",
	)
}

// TestRefusalLimitKeepsAFailedCount proves that a refusal whose entry the store
// did not keep stays in the count, in a request and in the flush at shutdown.
func TestRefusalLimitKeepsAFailedCount(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(errAuditDown))
	r.refuse(t, "192.0.2.9", accesstoken.ReasonUnknown, "")
	r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, "tok-1")
	r.decorator.flush(t.Context())

	if len(r.got()) != 0 || *r.failures == 0 {
		t.Fatal("the store kept an entry, or no failure was counted")
	}

	r.store.err = nil
	r.decorator.flush(t.Context())

	if got := standsFor(t, r.got()); got != 2 {
		t.Fatalf("the entries stand for %d refusals, want 2: %+v", got, r.got())
	}
}

// TestRefusalLimitWithNoAddress proves that refusals with no client address
// share one key and write no invented address.
func TestRefusalLimitWithNoAddress(t *testing.T) {
	t.Parallel()

	r := newLimitRig(newRecordingStore(nil))
	r.decorator.next = answerAuthenticator{
		err: &accesstoken.RefusalError{Reason: accesstoken.ReasonUnknown, TokenID: ""},
	}

	for range 3 {
		if _, err := r.decorator.AuthenticateToken(t.Context(), guess()); err == nil {
			t.Fatal("a refused value authenticated")
		}
	}

	r.decorator.flush(t.Context())

	r.wantReasons(t,
		"token:unknown||unknown token",
		"token:unknown||unknown token; 2 further refusals in the last window were not recorded one by one",
	)
}

// TestShutdownFlushWritesTokenRefusalCounts proves the wiring: the decorator of
// the server and the flush at shutdown use one limiter, so no refusal leaves
// the count when the server stops.
func TestShutdownFlushWritesTokenRefusalCounts(t *testing.T) {
	t.Parallel()

	cfg, flush := newGiveBackFlushServer(t)

	decorator := *newGateEnv(cfg).refusals
	decorator.next = answerAuthenticator{
		err: &accesstoken.RefusalError{Reason: accesstoken.ReasonRevoked, TokenID: "tok-1"},
	}

	for range 3 {
		if _, err := decorator.AuthenticateToken(refusalCtx(t), guess()); err == nil {
			t.Fatal("a refused value authenticated")
		}
	}

	flush(context.WithoutCancel(t.Context()))

	chain, isChain := cfg.namespaceStore.(audit.ChainStore)
	if !isChain {
		t.Fatalf("the namespace store %T keeps no audit chain", cfg.namespaceStore)
	}

	last, ok, err := chain.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("LastEntry = %v, %v", ok, err)
	}

	const want = "revoked; 2 further refusals in the last window were not recorded one by one; client 192.0.2.9"
	if last.TokenID != "tok-1" || last.Reason != want {
		t.Fatalf("last entry = %+v, want the token tok-1 and the reason %q", last, want)
	}
}
