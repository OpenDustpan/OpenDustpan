package profiletest_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// withPlan returns a document whose execution block runs program in a plan.
func withPlan(program string) string {
	return "schemaVersion: 1\nvalues:\n  region: a\nexecution:\n  commands:\n    plan:\n" +
		"      - { name: plan, role: tool, phase: plan, args: [" + program + "] }\n"
}

const withoutBlock = "schemaVersion: 1\nvalues:\n  region: a\n"

// checkExecutionRefused checks that err names the block, the action and the reason, and
// that the last of exactly one new entry is a denied one for profile:open.
func checkExecutionRefused(t *testing.T, f fixture, who string, before int, err error) {
	t.Helper()

	if _, ok := errors.AsType[*profile.RoutingError](err); !ok || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("error = %v, want a routing error", err)
	}

	for _, want := range []string{"execution", "profile:open", "can send the secrets"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q in it", err, want)
		}
	}

	all := f.m.entries[f.ns]
	if len(all) != before+1 {
		t.Fatalf("%d new entries, want 1", len(all)-before)
	}

	e := all[len(all)-1]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionProfileOpen) || e.Subject != who {
		t.Errorf("entry = %s %s by %s, want profile:open denied for %s", e.Action, e.Outcome, e.Subject, who)
	}
}

// TestProfileExecutionBlockDeniedAudit puts an execution block in place in each way that
// the service has, with profile:write and without profile:open.
func TestProfileExecutionBlockDeniedAudit(t *testing.T) {
	t.Parallel()

	// The profile has the revisions 1 (no block), 2 (tofu) and 3 (tofu, another region).
	// The tag live names revision 2.
	third := strings.Replace(withPlan("tofu"), "region: a", "region: b", 1)

	ways := map[string]func(f fixture, a *profile.Actor, target profile.Target) error{
		"create": func(f fixture, a *profile.Actor, _ profile.Target) error {
			_, _, err := f.svc.Create(t.Context(), a, f.ns, newProfileInput("clone", withPlan("tofu"), ""))

			return err
		},
		"change": func(f fixture, a *profile.Actor, target profile.Target) error {
			return saveDocument(t, f, a, target, withPlan("curl"))
		},
		"delete": func(f fixture, a *profile.Actor, target profile.Target) error {
			return saveDocument(t, f, a, target, withoutBlock)
		},
		"rollback": func(f fixture, a *profile.Actor, target profile.Target) error {
			a.By.Reason = "back"
			_, _, err := f.svc.Rollback(t.Context(), a, target, 3, 1)

			return err
		},
		"move of a tag": func(f fixture, a *profile.Actor, target profile.Target) error {
			return moveTag(t, f, a, target, tagAt("live", 1))
		},
		"new tag": func(f fixture, a *profile.Actor, target profile.Target) error {
			return moveTag(t, f, a, target, tagAt("next", 3))
		},
		// The tag live moves from revision 2 to 1.
		"retraction": func(f fixture, a *profile.Actor, target profile.Target) error {
			a.By.Reason = "bad"
			_, _, err := f.svc.Retract(t.Context(), a, target, 2, 1)

			return err
		},
	}

	for name, call := range ways {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			target := executionProfile(t, f, third)
			before := len(f.m.entries[f.ns])

			// A retraction needs profile:manage.
			who := "writer"
			if name == "retraction" {
				who = "manager"
			}

			checkExecutionRefused(t, f, who, before, call(f, actor(who), target))

			if err := call(f, actor("admin"), target); err != nil {
				t.Errorf("with profile:open: %v", err)
			}
		})
	}
}

// executionProfile makes the profile of TestProfileExecutionBlockDeniedAudit.
func executionProfile(t *testing.T, f fixture, third string) profile.Target {
	t.Helper()

	p, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("exec", withoutBlock, ""))
	if err != nil {
		t.Fatal(err)
	}

	target := f.target(profile.RefByID(p.ID))

	for i, doc := range []string{withPlan("tofu"), third} {
		in := profile.Change{Base: i + 1, Document: []byte(doc), Reason: ""}
		if _, _, err := f.svc.Save(t.Context(), actor("admin"), target, in); err != nil {
			t.Fatal(err)
		}
	}

	if err := moveTag(t, f, actor("admin"), target, tagAt("live", 2)); err != nil {
		t.Fatal(err)
	}

	return target
}

func tagAt(name profile.TagName, rev int) profile.Tag {
	return profile.Tag{Name: name, Revision: rev, UpdatedBy: "", UpdatedAt: time.Time{}}
}

func moveTag(t *testing.T, f fixture, a *profile.Actor, target profile.Target, tag profile.Tag) error {
	t.Helper()

	if _, _, err := f.svc.SetTag(t.Context(), a, target, tag.Name, tag.Revision); err != nil {
		return fmt.Errorf("set tag: %w", err)
	}

	return nil
}

func saveDocument(t *testing.T, f fixture, a *profile.Actor, target profile.Target, doc string) error {
	t.Helper()

	_, _, err := f.svc.Save(t.Context(), a, target, profile.Change{Base: 3, Document: []byte(doc), Reason: ""})
	if err != nil {
		return fmt.Errorf("save: %w", err)
	}

	return nil
}

// TestPlainChangeNextToABlock changes another field with profile:write only. The block is
// the same, so the save works.
func TestPlainChangeNextToABlock(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := executionProfile(t, f, strings.Replace(withPlan("tofu"), "region: a", "region: b", 1))

	if err := saveDocument(t, f, actor("writer"), target, withPlan("tofu")); err != nil {
		t.Errorf("a change of a plain value: %v", err)
	}
}

// TestProfileExecutionBlock sends blocks that are not valid to the save of a caller that
// has each action.
func TestProfileExecutionBlock(t *testing.T) {
	t.Parallel()

	large := strings.Repeat("x", execution.MaxBytes)

	for name, tc := range map[string]struct {
		doc  string
		want error
	}{
		"other field":     {withoutBlock + "execution: { pool: big }\n", profile.ErrInvalid},
		"no value":        {withoutBlock + "execution:\n", profile.ErrInvalid},
		"secret":          {withoutBlock + "execution: { image: { $secret: x } }\n", profile.ErrInvalid},
		"secret variable": {strings.Replace(withPlan("tofu"), "[tofu]", "[tofu], env: { $secret: x }", 1), profile.ErrInvalid},
		"expression":      {strings.Replace(withPlan("tofu"), "[tofu]", "[tofu, '${ values.region }']", 1), profile.ErrInvalid},
		"above the limit": {strings.Replace(withPlan("tofu"), "[tofu]", "[tofu, "+large+"]", 1), profile.ErrLimit},
		"large values":    {strings.Replace(withPlan("tofu"), "region: a", "region: "+large, 1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			_, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("exec", tc.doc, ""))
			if !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRefusedBlockDeniedAudit creates and saves blocks that the server refuses. Each one
// writes one denied entry with a fixed reason and no text of the block. Another document
// that is not valid writes none.
func TestRefusedBlockDeniedAudit(t *testing.T) {
	t.Parallel()

	large := strings.Repeat("x", execution.MaxBytes)

	for name, tc := range map[string]struct{ doc, reason string }{
		"above the limit": {
			strings.Replace(withPlan("tofu"), "[tofu]", "[tofu, "+large+"]", 1),
			"the execution block is above the limit",
		},
		// The seal of the secret writes the document again. The text starts with a space, so
		// the server writes it in double quotes, and each quote in it then takes two bytes.
		"above the limit after the seal": {
			"schemaVersion: 1\nvalues: { region: a, key: { $secret: s3cret } }\nexecution:\n  commands:\n    plan:\n" +
				"      - name: a\n        role: tool\n        phase: plan\n        args:\n          - tofu\n" +
				"          - |2-\n              " + strings.Repeat(`"`, execution.MaxBytes*2/3) + "\n",
			"the execution block is above the limit",
		},
		"other field": {withoutBlock + "execution: { hostile: big }\n", "the execution block is not valid"},
		"no block":    {withoutBlock + "hostile: 1\n", ""},
	} {
		f := newFixture(t)
		target := executionProfile(t, f, strings.Replace(withPlan("tofu"), "region: a", "region: b", 1))

		calls := map[string]func() error{
			"create": func() error {
				_, _, err := f.svc.Create(t.Context(), actor("writer"), f.ns, newProfileInput("clone", tc.doc, ""))

				return err
			},
			"save": func() error { return saveDocument(t, f, actor("writer"), target, tc.doc) },
		}

		for call, run := range calls {
			before := len(f.m.entries[f.ns])

			if err := run(); err == nil {
				t.Errorf("%s, %s: no error", name, call)
			}

			entries := f.m.entries[f.ns]
			if len(entries) < before {
				t.Fatalf("%s, %s: audit entries fell from %d to %d", name, call, before, len(entries))
			}
			if len(entries) == before {
				checkRefusedBlock(t, name+", "+call, nil, tc.reason)
				continue
			}
			checkRefusedBlock(t, name+", "+call, entries[before:], tc.reason)
		}
	}
}

func checkRefusedBlock(t *testing.T, name string, entries []audit.Entry, reason string) {
	t.Helper()

	if reason == "" {
		if len(entries) != 0 {
			t.Errorf("%s: %d entries, want none", name, len(entries))
		}

		return
	}

	if len(entries) != 1 {
		t.Fatalf("%s: %d entries, want 1", name, len(entries))
	}

	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionProfileWrite) ||
		e.Reason != reason || strings.Contains(fmt.Sprintf("%+v", e), "hostile") {
		t.Errorf("%s: entry = %+v, want profile:write denied with the reason %q", name, e, reason)
	}
}

// TestRoutingReasonIsForABlockOnly checks that a routing change with no block does not
// name commands.
func TestRoutingReasonIsForABlockOnly(t *testing.T) {
	t.Parallel()

	err := &profile.RoutingError{Changes: []string{"imports"}, MissingIDs: nil}
	if strings.Contains(err.Error(), "command") {
		t.Errorf("error = %v, want no reason about commands", err)
	}
}

// TestImportedBlockIsNotUsed imports a profile that has a block. The open gives the values
// of the imported profile and nothing of its block.
func TestImportedBlockIsNotUsed(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "base", withPlan("tofu"))
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\nvalues:\n  extra: b\n")

	_, data := openRef(t, fx)
	if len(data.Values) != 2 || data.Values["region"] != "a" || data.Values["extra"] != "b" {
		t.Errorf("values = %v, want region and extra only", data.Values)
	}
}

// TestLongTextOfADocumentIsCut sends documents whose errors repeat a key or an anchor. No
// error text is long, and none has a second line.
func TestLongTextOfADocumentIsCut(t *testing.T) {
	t.Parallel()

	// YAML allows a key of at most 1024 characters.
	long := strings.Repeat("Z", 1000)

	for name, doc := range map[string]string{
		"anchor":           withoutBlock + "execution: *" + long + "\n",
		"key twice":        withoutBlock + "execution: { " + long + ": 1, " + long + ": 2 }\n",
		"top-level key":    withoutBlock + long + ": 1\n",
		"line in a path":   withoutBlock + "providers: { a: { use: b, \"c\\nlevel=ERROR\": { $x: 1 } } }\n",
		"line in an entry": withoutBlock + "providers: { a: { use: b, \"$c\\nlevel=ERROR\": 1 } }\n",
		"line in a block":  withoutBlock + "providers: { \"a\\nlevel=ERROR\": 1 }\n",
		"id of a block":    withoutBlock + "providers: { \"a\\nlevel=ERROR\": { use: aws, id: BAD } }\n",
		"flag of a block":  withoutBlock + "providers: { \"a\\nlevel=ERROR\": { use: aws, allowUntrustedPreviews: 1 } }\n",
		"path of a value":  "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": { $bad: x } }\n",
		"path of a list":   "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": [{ $secret: x }] }\n",
		"two forms":        "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": { $value: x, $secret: y } }\n",
		"bad value":        "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": !!int abc }\n",
		"long path":        "schemaVersion: 1\nvalues: { " + long[:510] + ": { $value: x, $secret: y } }\n",
		"path above limit": "schemaVersion: 1\nvalues: { " + long + ": x }\n",
		"never store":      "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": { $value: x, $neverStore: true } }\n",
		"access":           "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": { $value: x, $access: write } }\n",
		"preview flag":     "schemaVersion: 1\nvalues: { \"a\\nlevel=ERROR\": { $secret: \"x\", $allowUntrustedPreviews: true } }\n",
		"long bad value":   "schemaVersion: 1\nvalues: { a: !!int " + long + " }\n",
		"entry key":        "schemaVersion: 1\nvalues: { a: { $" + long + ": x } }\n",
		"import":           withoutBlock + "imports: [" + long + "]\n",
	} {
		_, err := profile.ParseDocument([]byte(doc))
		if !errors.Is(err, profile.ErrInvalid) && !errors.Is(err, profile.ErrLimit) {
			t.Errorf("%s: error = %v, want ErrInvalid or ErrLimit", name, err)

			continue
		}

		if msg := err.Error(); len(msg) > 500 || strings.Contains(msg, "\n") {
			t.Errorf("%s: the text has %d bytes: %q", name, len(msg), msg)
		}
	}
}

// TestRefusalAnswersTheFaultWithAnAuditFault refuses a block, and a change that needs
// profile:open, while the audit store does not answer. The answer is the fault with
// no text of the refusal or of the store, and nothing is stored.
func TestRefusalAnswersTheFaultWithAnAuditFault(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		doc  string
		want error
	}{
		"block": {withoutBlock + "execution: { pool: big }\n", profile.ErrInvalid},
		"open":  {withPlan("curl"), identity.ErrDenied},
	} {
		var logs bytes.Buffer

		f := newFixtureWithLog(t, slog.New(slog.NewTextHandler(&logs, nil)))
		target := executionProfile(t, f, strings.Replace(withPlan("tofu"), "region: a", "region: b", 1))
		f.m.failAppend = true

		_, _, err := f.svc.Create(t.Context(), actor("writer"), f.ns, newProfileInput("clone", tc.doc, ""))
		if err == nil || errors.Is(err, tc.want) || !errors.Is(err, errAppend) {
			t.Errorf("%s: create = %v, want the fault of the audit store alone", name, err)
		}

		err = saveDocument(t, f, actor("writer"), target, tc.doc)
		if err == nil || errors.Is(err, tc.want) || !errors.Is(err, errAppend) {
			t.Errorf("%s: save = %v, want the fault of the audit store alone", name, err)
		}

		p, err := f.svc.Get(t.Context(), actor("admin"), target)
		if err != nil || p.Latest != 3 {
			t.Errorf("%s: newest revision = %d, %v, want 3", name, p.Latest, err)
		}

		checkDenialLog(t, logs.String(), errAppend.Error())
	}
}

// TestRefusalAnswersTheFaultWithNoFence refuses a block in a namespace that the server
// cannot read. The answer is the fault, because no entry can be written.
func TestRefusalAnswersTheFaultWithNoFence(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	f := newFixtureWithLog(t, slog.New(slog.NewTextHandler(&logs, nil)))
	in := newProfileInput("exec", withoutBlock+"execution: { pool: big }\n", "")

	if _, _, err := f.svc.Create(t.Context(), actor("admin"), "missing", in); err == nil ||
		errors.Is(err, profile.ErrInvalid) || !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("error = %v, want the fault of the missing namespace, not ErrInvalid", err)
	}

	checkDenialLog(t, logs.String(), "missing")
}

// checkDenialLog checks that the log tells the operator that an entry of a refused change
// was not written, without revealing the cause.
func checkDenialLog(t *testing.T, logs, cause string) {
	t.Helper()

	if !strings.Contains(logs, "the audit entry of a refusal was not written") || strings.Contains(logs, cause) {
		t.Errorf("log = %q, want a warning without the cause %q", logs, cause)
	}
}

// TestSealKeepsEachScript seals a profile with a secret and with scripts whose text depends
// on the indentation. The stored document has the commands of the author.
func TestSealKeepsEachScript(t *testing.T) {
	t.Parallel()

	for name, script := range map[string]string{
		"indented first line": "|2\n              a\n            b\n",
		"empty first line":    "|\n\n            a\n            b\n",
	} {
		text := []byte("schemaVersion: 1\nvalues: { key: { $secret: hidden } }\n" +
			"execution:\n  commands:\n    plan:\n      - name: a\n        role: tool\n        phase: plan\n" +
			"        args:\n          - " + script)

		doc, err := profile.ParseDocument(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		stored, err := doc.Seal(func(plain [][]byte) ([][]byte, error) { return plain, nil })
		if err != nil {
			t.Fatalf("%s: Seal: %v", name, err)
		}

		if got, want := scriptOf(t, stored), scriptOf(t, text); got != want || got == "" {
			t.Errorf("%s: stored script = %q, want %q", name, got, want)
		}
	}
}

// scriptOf reads the argument of the one step of a profile with a plain YAML decoder.
func scriptOf(t *testing.T, text []byte) string {
	t.Helper()

	type step struct {
		Args []string `yaml:"args"`
	}

	type block struct {
		Commands map[string][]step `yaml:"commands"`
	}

	var doc struct {
		Execution block `yaml:"execution"`
	}

	if err := yaml.Unmarshal(text, &doc); err != nil || len(doc.Execution.Commands["plan"]) != 1 ||
		len(doc.Execution.Commands["plan"][0].Args) != 1 {
		t.Fatalf("stored document: %v\n%s", err, text)
	}

	return doc.Execution.Commands["plan"][0].Args[0]
}

// TestRestoreOfABlockNeedsOpen restores a deleted profile with a block, with
// profile:manage and without profile:open.
func TestRestoreOfABlockNeedsOpen(t *testing.T) {
	t.Parallel()

	f, id := deletedProfile(t, withPlan("curl"))
	before := len(f.m.entries[f.ns])

	_, err := f.svc.Restore(t.Context(), actor("manager"), f.ns, id, "")
	checkExecutionRefused(t, f, "manager", before, err)

	if _, err = f.svc.Restore(t.Context(), actor("admin"), f.ns, id, ""); err != nil {
		t.Errorf("with profile:open: %v", err)
	}
}

// TestExpiredProfileRestore reports a closed recovery window before checking
// the right to restore the execution block. The caller must see no block.
func TestExpiredProfileRestore(t *testing.T) {
	t.Parallel()

	f, id := deletedProfile(t, withPlan("curl"))
	stored := f.m.profiles[id]
	if stored == nil {
		t.Fatal("missing deleted profile")
	}

	stored.purgeAfter = time.Time{}
	before := len(f.m.entries[f.ns])
	_, err := f.svc.Restore(t.Context(), actor("manager"), f.ns, id, "")
	if !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("restore after the recovery window = %v, want not found", err)
	}

	all := f.m.entries[f.ns]
	if len(all) != before+1 || all[len(all)-1].Outcome != audit.OutcomeFailure {
		t.Errorf("%d new entries, want 1 with the outcome failure", len(all)-before)
	}
}

// TestRestoreWithNoNewestBlock restores a deleted profile that has a block in an older
// revision only. It needs no profile:open.
func TestRestoreWithNoNewestBlock(t *testing.T) {
	t.Parallel()

	f, id := deletedProfile(t, withoutBlock)

	if _, err := f.svc.Restore(t.Context(), actor("manager"), f.ns, id, ""); err != nil {
		t.Errorf("restore with no block: %v", err)
	}
}

// TestRestoreOfADamagedDocument restores a deleted profile whose stored document does not
// parse. The answer has no part of the document, the audit log gets one entry with the
// outcome failure, and the profile stays deleted.
func TestRestoreOfADamagedDocument(t *testing.T) {
	t.Parallel()

	f, id := deletedProfile(t, withoutBlock)
	stored := f.m.profiles[id]
	if stored == nil || len(stored.revisions) == 0 {
		t.Fatal("missing deleted profile or its newest revision")
	}

	revs := stored.revisions
	revs[len(revs)-1].Document = []byte(withoutBlock + "HIDDENKEY: 1\n")
	before := len(f.m.entries[f.ns])

	_, err := f.svc.Restore(t.Context(), actor("admin"), f.ns, id, "")
	if !errors.Is(err, profile.ErrInvalid) || strings.Contains(err.Error(), "HIDDENKEY") {
		t.Errorf("error = %v, want ErrInvalid with no text of the document", err)
	}

	all := f.m.entries[f.ns]
	if len(all) != before+1 || all[len(all)-1].Outcome != audit.OutcomeFailure {
		t.Errorf("%d new entries, want 1 with the outcome failure", len(all)-before)
	}

	if current := f.m.profiles[id]; current == nil || !current.deleted {
		t.Error("the profile disappeared or is live")
	}
}

// deletedProfile makes the profile of executionProfile with newest as its last document,
// and deletes it.
func deletedProfile(t *testing.T, newest string) (fixture, profile.ID) {
	t.Helper()

	f := newFixture(t)
	target := executionProfile(t, f, newest)

	p, err := f.svc.Get(t.Context(), actor("admin"), target)
	if err != nil {
		t.Fatal(err)
	}

	err = f.svc.Delete(t.Context(), actor("manager"), target, profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatal(err)
	}

	return f, p.ID
}
