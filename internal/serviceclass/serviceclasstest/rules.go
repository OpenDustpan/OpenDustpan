package serviceclasstest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// RunRules runs the cases of serviceclass.RuleStore.
func RunRules(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, []suiteCase{
		{name: "create, get and list", run: rulesCreate},
		{name: "a rule that CreateRule did not make", run: rulesNotNew},
		{name: "existing persons refuse the rule", run: rulesRefuse},
		{name: "existing persons stay with skip", run: rulesSkip},
		{name: "the owner is an enabled person", run: rulesOwner},
		{name: "update", run: rulesUpdate},
		{name: "update refuses", run: rulesUpdateRefused},
		{name: "delete", run: rulesDelete},
		{name: "a rule that is not valid", run: rulesUnread},
		{name: "preview leaves out what no rule changes", run: rulesPreview},
		{name: "preview counts each row that is not valid", run: rulesPreviewUnread},
		{name: "preview reads each page", run: rulesPreviewPages},
		{name: "a write with no valid entry changes nothing", run: rulesNoEntry},
	})
}

func rulesCreate(t *testing.T, h Harness) {
	t.Helper()

	set, err := h.Store.ListClassificationRules(t.Context())
	if err != nil || len(set.Rules) != 0 || len(set.Unread) != 0 {
		t.Fatalf("list of a fresh store = %+v, %v", set, err)
	}

	addPrincipal(t, h, person(adminID, "corp:admin"))

	late := newRule(t, ruleWrite(t, svcGlob, adminID, serviceclass.ExistingRefuse, 1))
	early := newRule(t, ruleWrite(t, botGlob, "", serviceclass.ExistingSkip, 0))

	storeRule(t, h, late)
	storeRule(t, h, early)

	wantChanges(
		t, lastEntry(t, h, serviceclass.RuleRef(early.ID())),
		change{key: keyGlob, old: "", value: botGlob}, change{key: keyOwner, old: "", value: ""},
		change{key: "existingPrincipals", old: "", value: "skip"},
		change{key: "matchedCount", old: "", value: "0"}, change{key: "unknownUsernames", old: "", value: "1"},
	)

	set, err = h.Store.ListClassificationRules(t.Context())
	if err != nil || !slices.Equal(set.Rules, []serviceclass.Rule{early, late}) {
		t.Errorf("list = %+v, %v; want the order of the creation time", set.Rules, err)
	}

	before := entries(t, h)
	_, err = h.Store.CreateClassificationRule(t.Context(), late, entry())
	wantError(t, "a second create", err, serviceclass.ErrRuleExists)

	_, err = h.Store.GetClassificationRule(t.Context(), "scr-none")
	wantError(t, "get of no rule", err, serviceclass.ErrRuleNotFound)
	wantNoEntry(t, h, before)
}

// storeRule creates r and wants it back.
func storeRule(t *testing.T, h Harness, r serviceclass.Rule) {
	t.Helper()

	if _, err := h.Store.CreateClassificationRule(t.Context(), r, entry()); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := h.Store.GetClassificationRule(t.Context(), r.ID())
	if err != nil || got != r {
		t.Errorf("get = %+v, %v; want %+v", got, err, r)
	}
}

func rulesNotNew(t *testing.T, h Harness) {
	t.Helper()

	_, err := h.Store.CreateClassificationRule(t.Context(), serviceclass.Rule{}, entry())
	wantError(t, "create of the zero rule", err, serviceclass.ErrRuleInvalid)

	_, err = h.Store.PreviewClassificationRule(t.Context(), serviceclass.Rule{})
	wantError(t, "preview of the zero rule", err, serviceclass.ErrRuleInvalid)

	second, err := newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingSkip, 0)).
		Update(ruleWrite(t, svcGlob, "", serviceclass.ExistingSkip, 1))
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	_, err = h.Store.CreateClassificationRule(t.Context(), second, entry())
	wantError(t, "create of a second revision", err, serviceclass.ErrRuleInvalid)
	wantCount(t, h, "rules", `SELECT COUNT(*) FROM service_classification_rules`, 0)
}

func rulesRefuse(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, "svc-old")

	before := entries(t, h)
	r := newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingRefuse, 0))

	_, err := h.Store.CreateClassificationRule(t.Context(), r, entry())

	var refused *serviceclass.RefusedError
	if !errors.As(err, &refused) || refused.Count != 1 {
		t.Errorf("create = %v, want a refusal with the count 1", err)
	}

	wantNoEntry(t, h, before)
	wantCount(t, h, "rules", `SELECT COUNT(*) FROM service_classification_rules`, 0)

	free := newRule(t, ruleWrite(t, botGlob, "", serviceclass.ExistingRefuse, 0))
	if _, err := h.Store.CreateClassificationRule(t.Context(), free, entry()); err != nil {
		t.Errorf("create of a rule with no match: %v", err)
	}
}

func rulesSkip(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, "prn-b", "corp:b", "svc-b")
	addAccount(t, h, "prn-a", "corp:a", svcName)
	addAccount(t, h, "prn-c", "corp:c", "carol")
	addPrincipal(t, h, person("prn-unknown", "corp:unknown"))
	addAccount(t, h, "prn-bad", "corp:bad", "dave")
	h.ExecForTest(t, `UPDATE external_principals SET owner_id = 'dave' WHERE principal_id = 'prn-bad'`)

	r := newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingSkip, 0))

	preview, err := h.Store.PreviewClassificationRule(t.Context(), r)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}

	m, err := h.Store.CreateClassificationRule(t.Context(), r, entry())
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	for _, got := range []serviceclass.Matches{preview, m} {
		if !slices.Equal(got.Set.IDs(), []string{"prn-a", "prn-b"}) || got.Set.Unknown() != 1 || got.Unreadable != 1 {
			t.Errorf("matches = %v, unknown %d, unreadable %d; want prn-a and prn-b, 1, 1",
				got.Set.IDs(), got.Set.Unknown(), got.Unreadable)
		}
	}

	if preview.Set.Digest() != m.Set.Digest() {
		t.Error("the preview and the write have two digests of one set")
	}

	wantChanges(
		t, lastEntry(t, h, serviceclass.RuleRef(r.ID())),
		change{key: "matchedPrincipals", old: "", value: "prn-a\nprn-b"},
		change{key: "matchedPrincipalsComplete", old: "", value: "true"},
		change{key: "matchedCount", old: "", value: "2"},
		change{key: "matchedDigest", old: "", value: m.Set.Digest()},
		change{key: "unknownUsernames", old: "", value: "1"},
		change{key: "unreadablePrincipals", old: "", value: "1"},
	)
	wantKind(t, h, "prn-a", principal.KindPerson)
	wantKind(t, h, "prn-b", principal.KindPerson)
}

func rulesOwner(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range badOwners(t, h) {
		r := newRule(t, ruleWrite(t, svcGlob, id, serviceclass.ExistingSkip, 0))
		_, err := h.Store.CreateClassificationRule(t.Context(), r, entry())
		wantError(t, "owner "+id, err, serviceclass.ErrOwnerInvalid)
	}

	r := addRule(t, h, svcGlob)
	w := ruleWrite(t, svcGlob, "prn-disabled", serviceclass.ExistingSkip, 1)
	_, _, err := h.Store.UpdateClassificationRule(t.Context(), r.ID(), 1, w, entry())
	wantError(t, "update with a disabled owner", err, serviceclass.ErrOwnerInvalid)
}

// deletedID is a principal that a case deletes.
const deletedID = "prn-deleted"

// badOwners stores the principals that cannot be an owner and returns the IDs,
// with one ID of no principal.
func badOwners(t *testing.T, h Harness) []string {
	t.Helper()

	service := person(serviceID, "corp:service")
	service.Kind = principal.KindService
	addPrincipal(t, h, service)

	for _, id := range []string{"prn-disabled", deletedID} {
		addPrincipal(t, h, person(id, "corp:"+id))
	}

	h.ExecForTest(t, `UPDATE principals SET disabled_at_ms = 1 WHERE id = 'prn-disabled'`)
	h.ExecForTest(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-deleted'`)

	return []string{noID, serviceID, "prn-disabled", deletedID}
}

func rulesUpdate(t *testing.T, h Harness) {
	t.Helper()
	addPrincipal(t, h, person(adminID, "corp:admin"))

	r := addRule(t, h, svcGlob)
	w := ruleWrite(t, botGlob, adminID, serviceclass.ExistingRefuse, 1)

	got, _, err := h.Store.UpdateClassificationRule(t.Context(), r.ID(), 1, w, entry())
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	f, old := got.Fields(), r.Fields()
	if f.Revision != 2 || f.Glob.String() != botGlob || f.OwnerID != adminID || !f.UpdatedAt.Equal(w.At) ||
		!f.CreatedAt.Equal(old.CreatedAt) || f.CreatedBy != old.CreatedBy || f.Existing != serviceclass.ExistingRefuse {
		t.Errorf("updated rule = %+v", f)
	}

	stored, err := h.Store.GetClassificationRule(t.Context(), r.ID())
	if err != nil || stored != got {
		t.Errorf("get = %+v, %v; want %+v", stored, err, got)
	}

	wantChanges(
		t, lastEntry(t, h, serviceclass.RuleRef(r.ID())),
		change{key: keyGlob, old: svcGlob, value: botGlob}, change{key: keyOwner, old: "", value: adminID},
	)
}

func rulesUpdateRefused(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, "svc-old")

	r := addRule(t, h, svcGlob)
	before := entries(t, h)
	refuse := ruleWrite(t, svcGlob, "", serviceclass.ExistingRefuse, 1)

	// The rule has the same glob, and the persons that it matches still count.
	_, _, err := h.Store.UpdateClassificationRule(t.Context(), r.ID(), 1, refuse, entry())
	wantError(t, "update with an existing person", err, serviceclass.ErrReclassifyRefused)

	skip := ruleWrite(t, botGlob, "", serviceclass.ExistingSkip, 1)
	for _, revision := range []int64{0, 2} {
		_, _, err = h.Store.UpdateClassificationRule(t.Context(), r.ID(), revision, skip, entry())
		wantError(t, "update with another revision", err, serviceclass.ErrRuleStale)
	}

	_, _, err = h.Store.UpdateClassificationRule(t.Context(), "scr-none", 1, skip, entry())
	wantError(t, "update of no rule", err, serviceclass.ErrRuleNotFound)

	stored, err := h.Store.GetClassificationRule(t.Context(), r.ID())
	if err != nil || stored != r {
		t.Errorf("get = %+v, %v; want the first rule", stored, err)
	}

	wantNoEntry(t, h, before)
}

func rulesDelete(t *testing.T, h Harness) {
	t.Helper()

	r := addRule(t, h, svcGlob)
	addAccount(t, h, personID, personSubject, "svc-new")

	err := h.Store.DeleteClassificationRule(t.Context(), r.ID(), r.Fields().Revision+1, entry())
	wantError(t, "delete with another revision", err, serviceclass.ErrRuleStale)

	if err = h.Store.DeleteClassificationRule(t.Context(), r.ID(), 1, entry()); err != nil {
		t.Fatalf("delete: %v", err)
	}

	wantChanges(t, lastEntry(t, h, serviceclass.RuleRef(r.ID())), change{key: keyGlob, old: svcGlob, value: ""})

	before := entries(t, h)
	err = h.Store.DeleteClassificationRule(t.Context(), r.ID(), 1, entry())
	wantError(t, "a second delete", err, serviceclass.ErrRuleNotFound)
	wantNoEntry(t, h, before)

	f := getExternal(t, h, personID)
	if f.Record.Kind != principal.KindService || f.Classification.RuleID() != r.ID() {
		t.Errorf("principal after the delete = %+v, want its classification", f)
	}
}

func rulesUnread(t *testing.T, h Harness) {
	t.Helper()

	bad := addRule(t, h, svcGlob)
	breakRules(t, h)

	good := addRule(t, h, botGlob)

	set, err := h.Store.ListClassificationRules(t.Context())
	if err != nil || !slices.Equal(set.Rules, []serviceclass.Rule{good}) ||
		!slices.Equal(set.Unread, []serviceclass.UnreadRule{{ID: bad.ID(), Revision: 1}}) {
		t.Errorf("list = %+v, %v", set, err)
	}

	_, err = h.Store.GetClassificationRule(t.Context(), bad.ID())
	wantError(t, "get", err, serviceclass.ErrRulesUnread)

	w := ruleWrite(t, svcGlob, "", serviceclass.ExistingSkip, 1)
	_, _, err = h.Store.UpdateClassificationRule(t.Context(), bad.ID(), 1, w, entry())
	wantError(t, "update", err, serviceclass.ErrRulesUnread)

	if err = h.Store.DeleteClassificationRule(t.Context(), bad.ID(), 1, entry()); err != nil {
		t.Errorf("delete: %v", err)
	}

	// The value that is not valid does not reach the audit log.
	wantChanges(t, lastEntry(t, h, serviceclass.RuleRef(bad.ID())), change{key: keyGlob, old: "", value: ""})
}

func rulesPreview(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{"prn-match", "prn-glass", "prn-temp", deletedID, serviceID} {
		addAccount(t, h, id, "corp:"+id, "svc-"+id)
	}

	local := person("prn-local", "local:svc-local")
	local.Source = principal.SourceLocal
	addPrincipal(t, h, local)

	h.ExecForTest(t, `UPDATE principals SET break_glass = (1 = 1) WHERE id = 'prn-glass'`)
	h.ExecForTest(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-deleted'`)
	h.ExecForTest(t, `UPDATE principals SET kind = 'service' WHERE id = 'prn-service'`)
	makeTempAdmin(t, h, "prn-temp", "corp:prn-temp")

	r := newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingRefuse, 0))

	before := entries(t, h)

	m, err := h.Store.PreviewClassificationRule(t.Context(), r)
	if err != nil || !slices.Equal(m.Set.IDs(), []string{"prn-match"}) || m.Set.Unknown() != 0 || m.Unreadable != 0 {
		t.Errorf("preview = %v, unknown %d, unreadable %d, %v; want prn-match alone",
			m.Set.IDs(), m.Set.Unknown(), m.Unreadable, err)
	}

	wantNoEntry(t, h, before)
	wantCount(t, h, "rules", `SELECT COUNT(*) FROM service_classification_rules`, 0)
}

// rulesPreviewUnread stores external values that are not valid for a service
// principal, and values for a principal whose subject is of no sign-in provider.
// The preview counts both, whatever the kind and the subject are.
func rulesPreviewUnread(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	h.ExecForTest(t, `UPDATE external_principals SET classification_rule_id = 'x' WHERE principal_id = 'prn-person'`)

	local := person("prn-local", "local:svc-local")
	local.Source = principal.SourceLocal
	addPrincipal(t, h, local)
	h.ExecForTest(t, `INSERT INTO external_principals
			(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
		VALUES ('prn-local', 'svc-local', '', 0, '', '')`)

	m, err := h.Store.PreviewClassificationRule(
		t.Context(), newRule(t, ruleWrite(t, "bot-*", "", serviceclass.ExistingRefuse, 1)),
	)
	if err != nil || len(m.Set.IDs()) != 0 || m.Unreadable != 2 {
		t.Errorf("preview = %v, unreadable %d, %v; want no match and 2 unreadable", m.Set.IDs(), m.Unreadable, err)
	}

	_, err = h.Store.GetExternalPrincipal(t.Context(), "prn-local")
	wantError(t, "get of a local user with external values", err, serviceclass.ErrPrincipalUnread)
}

func makeTempAdmin(t *testing.T, h Harness, id, subject string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
		VALUES ('`+id+`', '`+subject+`', 9000000000000, 1, 'host', 'recovery')`)
}

// rulesPreviewPages stores more persons than one page of a read has.
func rulesPreviewPages(t *testing.T, h Harness) {
	t.Helper()

	const persons = 1203

	h.ExecForTest(t, `INSERT INTO principals (id, subject, kind, source, created_at_ms, updated_at_ms)
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1203)
		SELECT 'prn-p' || i, 'corp:p' || i, 'person', 'oidc', 1, 1 FROM n`)
	h.ExecForTest(t, `INSERT INTO external_principals
		(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
		SELECT id, 'svc-' || id, '', 0, '', '' FROM principals WHERE subject LIKE 'corp:p%'`)

	m, err := h.Store.PreviewClassificationRule(
		t.Context(), newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingRefuse, 0)),
	)
	if err != nil || m.Set.Count() != persons || m.Unreadable != 0 {
		t.Errorf("preview = %d persons, %d unreadable, %v; want %d", m.Set.Count(), m.Unreadable, err, persons)
	}
}

func rulesNoEntry(t *testing.T, h Harness) {
	t.Helper()

	r := addRule(t, h, svcGlob)
	bad := entry()
	bad.At = time.Time{}

	second := newRule(t, ruleWrite(t, botGlob, "", serviceclass.ExistingSkip, 0))
	_, err := h.Store.CreateClassificationRule(t.Context(), second, bad)
	wantError(t, "create", err, audit.ErrInvalidEntry)

	_, _, err = h.Store.UpdateClassificationRule(
		t.Context(), r.ID(), 1, ruleWrite(t, botGlob, "", serviceclass.ExistingSkip, 1), bad,
	)
	wantError(t, "update", err, audit.ErrInvalidEntry)
	wantError(
		t, "delete", h.Store.DeleteClassificationRule(t.Context(), r.ID(), 1, bad), audit.ErrInvalidEntry,
	)

	set, err := h.Store.ListClassificationRules(t.Context())
	if err != nil || !slices.Equal(set.Rules, []serviceclass.Rule{r}) {
		t.Errorf("list = %+v, %v; want the first rule", set.Rules, err)
	}
}
