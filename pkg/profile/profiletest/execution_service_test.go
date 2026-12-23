package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
