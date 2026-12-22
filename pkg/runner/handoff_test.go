package runner_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

const hostileSecret = runner.HandoffTokenPrefix + "hostile-secret-value"

var errDriver = errors.New("driver text")

// none is the refusal that a constructor returns for an error that is no
// refusal.
func none() runner.HandoffRefusal {
	return runner.HandoffRefusal{Reason: "", Runner: "", Verified: false}
}

func refusalOf(reason runner.HandoffReason, id string, verified bool) runner.HandoffRefusal {
	return runner.HandoffRefusal{Reason: reason, Runner: id, Verified: verified}
}

func TestNewHandoffRefusal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want runner.HandoffRefusal
		ok   bool
	}{
		{"unknown", fmt.Errorf("select: %w", runner.ErrNotFound), refusalOf(runner.HandoffUnknown, "", false), true},
		{"expired", fmt.Errorf("check: %w", runner.ErrTokenExpired), refusalOf(runner.HandoffExpired, "", false), true},
		{"used", fmt.Errorf("check: %w", runner.ErrTokenUsed), refusalOf(runner.HandoffUsed, "", false), true},
		{"claim lost", runner.ErrClaimLost, refusalOf(runner.HandoffClaimLost, "", false), true},
		{"wrong runner", runner.ErrWrongRunner, refusalOf(runner.HandoffWrongRunner, "", false), true},
		{"database error", errDriver, none(), false},
		{"bad proof", runner.ErrBadProof, none(), false},
		{"no error", nil, none(), false},
	}

	for _, tc := range cases {
		got, ok := runner.NewHandoffRefusal(tc.err)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: NewHandoffRefusal = %+v, %v, want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestNewVerifiedHandoffRefusal(t *testing.T) {
	t.Parallel()

	got, ok := runner.NewVerifiedHandoffRefusal(runner.ErrWrongRunner, "rn-abc123")
	if !ok || got != refusalOf(runner.HandoffWrongRunner, "rn-abc123", true) {
		t.Errorf("NewVerifiedHandoffRefusal = %+v, %v, want wrong-runner of rn-abc123, verified", got, ok)
	}

	if got, ok = runner.NewVerifiedHandoffRefusal(errDriver, "rn-abc123"); ok || got != none() {
		t.Errorf("NewVerifiedHandoffRefusal of a database error = %+v, %v, want none", got, ok)
	}

	// Hostile runner ID: the form check drops it, even for a verified refusal.
	for _, id := range []string{hostileSecret, "rn-abc\nforged", "rn-" + strings.Repeat("a", 100), runner.RunnerIDPrefix} {
		got, ok = runner.NewVerifiedHandoffRefusal(runner.ErrClaimLost, id)
		if !ok || got.Runner != "" || !got.Verified {
			t.Errorf("NewVerifiedHandoffRefusal with ID %q = %+v, %v, want an empty runner", id, got, ok)
		}
	}
}

func TestValidRunnerID(t *testing.T) {
	t.Parallel()

	for id, want := range map[string]bool{
		"rn-abc123": true, "rn-A_b-9": true, "": false, "rn-": false, hostileSecret: false,
		"rn-abc\r\nforged": false, "rn-" + strings.Repeat("a", 100): false, "rn-a b": false,
	} {
		if got := runner.ValidRunnerID(id); got != want {
			t.Errorf("ValidRunnerID(%q) = %v, want %v", id, got, want)
		}
	}
}

// TestWrongRunnerIsAClaimLoss proves that ErrWrongRunner keeps every check for
// ErrClaimLost working, so the answer to the runner does not change.
func TestWrongRunnerIsAClaimLoss(t *testing.T) {
	t.Parallel()

	if !errors.Is(runner.ErrWrongRunner, runner.ErrClaimLost) {
		t.Error("ErrWrongRunner does not wrap ErrClaimLost")
	}
}

// producer is one case of the table of producers: the event, and either the
// code of this package that makes it, or the adapter file that must name it.
type producer struct {
	event  runner.Event
	made   func() runner.Event
	dir    string
	file   string
	symbol string
}

func producerIn(dir, file, symbol string, event runner.Event) producer {
	return producer{event: event, made: nil, dir: dir, file: file, symbol: symbol}
}

func producers() []producer {
	refusal, _ := runner.NewHandoffRefusal(runner.ErrNotFound)
	rejoined := new(runner.Joined)
	rejoined.Rejoined = true

	return []producer{
		producerIn("runnerpools", "admin.go", "runner.EventPoolCreated", runner.EventPoolCreated),
		producerIn("runnerpools", "admin.go", "runner.EventPoolChanged", runner.EventPoolChanged),
		producerIn("runnerpools", "admin.go", "runner.EventPoolDeleted", runner.EventPoolDeleted),
		producerIn("runnerpools", "admin.go", "runner.EventJoinTokenCreated", runner.EventJoinTokenCreated),
		producerIn("runnerpools", "admin.go", "runner.EventJoinTokenRevoked", runner.EventJoinTokenRevoked),
		producerIn("runnerpools", "admin.go", "runner.EventRunnerDrained", runner.EventRunnerDrained),
		producerIn("runnerpools", "admin.go", "runner.EventRunnerRetired", runner.EventRunnerRetired),
		producerIn("runnerapi", "protocol.go", "runner.EventKeyRotated", runner.EventKeyRotated),
		{runner.EventRunnerJoined, func() runner.Event { return runner.JoinEvent(new(runner.Joined)) }, "", "", ""},
		{runner.EventRunnerRejoined, func() runner.Event { return runner.JoinEvent(rejoined) }, "", "", ""},
		{runner.EventHandoffRefused, refusal.Event, "runnerapi", "handoffaudit.go", "ref.Event()"},
		producerIn("runnerapi", "handoffaudit.go", "runner.EventHandoffReplaced", runner.EventHandoffReplaced),
		producerIn("runnerapi", "claim_refusal.go", "runner.EventClaimRefused", runner.EventClaimRefused),
		producerIn("runnerapi", "claim_release.go", "runner.EventClaimReleased", runner.EventClaimReleased),
	}
}

// check reports the problems of one case: the producer made another event,
// the event has no rule, or the adapter file does not name it. Management
// events live in internal/api/runnerpools; protocol events live in
// internal/api/runnerapi.
func (p *producer) check(_ *os.Root) []string {
	var problems []string

	if _, ok := runner.AuditRules()[p.event]; !ok {
		problems = append(problems, "case for event "+string(p.event)+", which has no audit rule")
	}

	if p.made != nil && p.made() != p.event {
		problems = append(problems, fmt.Sprintf("event %s: the producer made %s", p.event, p.made()))
	}

	if p.file == "" {
		return problems
	}

	repo, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		return []string{fmt.Sprintf("event %s: open the repository: %v", p.event, err)}
	}

	defer func() {
		if closeErr := repo.Close(); closeErr != nil {
			problems = append(problems, fmt.Sprintf("close the repository: %v", closeErr))
		}
	}()

	src, err := fs.ReadFile(repo.FS(), filepath.Join("internal", "api", p.dir, p.file))
	if err != nil || !strings.Contains(string(src), p.symbol) {
		problems = append(problems, fmt.Sprintf("event %s: %s/%s does not name %s (%v)",
			p.event, p.dir, p.file, p.symbol, err))
	}

	return problems
}

// TestEveryAuditEventHasAProducer fails when an event of AuditRules is not
// produced by any case of the table of producers, and when a case names an
// event that has no rule. A case either calls the code of this package that
// makes the event, or names the adapter file that must name the event.
func TestEveryAuditEventHasAProducer(t *testing.T) {
	t.Parallel()

	adapter, err := os.OpenRoot(filepath.Join("..", "..", "internal", "api", "runnerpools"))
	if err != nil {
		t.Fatalf("open the adapter directory: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := adapter.Close(); closeErr != nil {
			t.Errorf("close the adapter directory: %v", closeErr)
		}
	})

	// Events with a rule and no producer yet. A case for one of them fails the
	// test, so this list shrinks when its producer lands.
	unproduced := map[runner.Event]bool{
		runner.EventCredentialsIssued:        true,
		runner.EventPoolProxySettingsChanged: true,
		runner.EventProxySessionOpened:       true,
		runner.EventProxyCredentialIssued:    true,
	}
	claimed := map[runner.Event]bool{}

	for _, p := range producers() {
		if claimed[p.event] || unproduced[p.event] {
			t.Errorf("event %s has two cases, or has a case and is listed as unproduced", p.event)
		}

		claimed[p.event] = true

		for _, problem := range p.check(adapter) {
			t.Error(problem)
		}
	}

	for event := range runner.AuditRules() {
		if !claimed[event] && !unproduced[event] {
			t.Errorf("event %s has an audit rule and no producer in the table", event)
		}
	}
}
