package requesttest

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

const (
	requests  = `UPDATE self_service_requests SET `
	revisions = `UPDATE self_service_revisions SET `
)

// runRows changes one stored row as another version or a restore could, and
// proves that the store does not serve it, does not write over it, and that
// the check of a staged backup refuses it.
func runRows(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, tc := range []struct{ name, update string }{
		{"a blueprint name that is not valid", requests + `blueprint = 'a/b'`},
		{"a home that is not JSON", requests + `home_json = '{'`},
		{"a home with an unknown field", requests + `home_json = replace(home_json, '{', '{"x":1,')`},
		{"a home with text after it", requests + `home_json = home_json || '{}'`},
		{"a home with an unknown kind", requests + `home_json = replace(home_json, '"git"', '"ftp"')`},
		{"quota scopes that are no list", requests + `quota_scopes_json = '{}'`},
		{"an empty quota scope", requests + `quota_scopes_json = '[""]'`},
		{"an ensure with no applied revision", requests + `ensure = 'absent'`},
		{"an applied revision with no ensure", requests + `applied_revision = 1`},
		{"a unit name that is not valid", requests + `unit_name = 'a:b'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			req := storedRow(t, &h)
			exec(t, &h, tc.update)

			all := selfservice.ListFilter{Namespace: "", Blueprint: "", UnitID: "", States: nil, After: "", Limit: 0}
			_, err := h.Requests(nil).ListRequests(t.Context(), all)
			wantErr(t, "ListRequests()", err, h.Corrupt)

			// A row with another blueprint name is another request.
			if !strings.Contains(tc.update, "SET blueprint") {
				_, err = h.Requests(nil).Get(t.Context(), req.Ref)
				wantErr(t, "Get()", err, h.Corrupt)

				_, err = h.Requests(nil).
					Change(t.Context(), move(&req, selfservice.StateRunning), h.Fence, []audit.Entry{entry(Ours)})
				wantErr(t, "Change()", err, h.Corrupt)
			}

			wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
		})
	}

	runRevisionRows(t, newHarness)
}

// runRevisionRows is runRows for the rows of revisions.
func runRevisionRows(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, tc := range []struct{ name, update string }{
		{"a document that is not JSON", revisions + `document_json = '{'`},
		{"a document with an unknown field", revisions + `document_json = replace(document_json, '{"', '{"x":1,"')`},
		{
			"a document of another request",
			revisions + `document_json = replace(document_json, '"name":"orders-db"', '"name":"other"')`,
		},
		{
			"a document of another namespace",
			revisions + `document_json = replace(document_json, '"payments"', '"billing"')`,
		},
		{"a blueprint version that the document does not pin", revisions + `blueprint_version = 2`},
		{"a key ID with a slash", revisions + `key_id = 'a/b'`},
		{"a record that is not JSON", revisions + `record_json = 'x'`},
		{"a record with an unknown field", revisions + `record_json = '{"decision":{"effect":"allow"},"x":1}'`},
		{"a record with no decision", revisions + `record_json = '{}'`},
		{"a decision with an unknown effect", revisions + `record_json = '{"decision":{"effect":"maybe"}}'`},
		{"a decision to deny", revisions + `record_json = '{"decision":{"effect":"deny"}}'`},
		{"an approve with no requirement", revisions + `record_json = '{"decision":{"effect":"approve"}}'`},
		{
			"an approve that needs no approval",
			revisions + `record_json = '{"decision":{"effect":"approve","approvals":[{"rule":"dba","count":0}]}}'`,
		},
		{
			"an engine decision that is not valid",
			revisions + `record_json = '{"decision":{"effect":"allow"},"decisions":[{"point":"submit","inputDigest":"",` +
				`"decision":{"effect":"maybe"}}]}'`,
		},
		{"an API revision with a commit", revisions + `git_commit = 'c0ffee'`},
		{"a git revision with no commit", revisions + `origin = 'git'`},
		{"a revision with no deadline", revisions + `deadline_at_ms = 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			req := storedRow(t, &h)
			exec(t, &h, tc.update)

			_, err := h.Requests(nil).Revision(t.Context(), req.ID, 1)
			wantErr(t, "Revision()", err, h.Corrupt)

			_, err = h.Requests(nil).
				Change(t.Context(), move(&req, selfservice.StateRunning), h.Fence, []audit.Entry{entry(Ours)})
			wantErr(t, "Change()", err, h.Corrupt)
			wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
		})
	}

	t.Run("a revision after the last one", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		req := storedRow(t, &h)
		req = change(t, &h, move(&req, selfservice.StateFailed))
		s := create(name)
		s.Request = req
		submit(t, &h, s)
		exec(t, &h, requests+`last_revision = 1`)
		wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
	})

	runAppliedRows(t, newHarness)
	runStagedReferences(t, newHarness)

	t.Run("a request with no last revision", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		storedRow(t, &h)
		exec(t, &h, requests+`last_revision = 2`)
		wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
	})
}

// runStagedReferences breaks one reference of good rows. A read of one row does
// not see it, and the check of a staged backup refuses it.
func runStagedReferences(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, tc := range []struct {
		name    string
		updates []string
	}{
		{"an applied revision that is in flight", []string{requests + `applied_revision = 2, ensure = 'present'`}},
		{"an applied revision that failed", []string{requests + `applied_revision = 1, ensure = 'present'`}},
		{"an applied revision that does not exist", []string{
			`DELETE FROM self_service_revisions WHERE number = 1`,
			requests + `applied_revision = 1, ensure = 'present'`,
		}},
		{"a revision with the unit that does not exist", []string{
			`DELETE FROM self_service_revisions WHERE number = 1`,
			requests + `unit_tool = 'opentofu', unit_id = 'ws-1', unit_revision = 1`,
		}},
		{"a reservation that does not exist", []string{revisions + `reservation_id = 'gone'`}},
		{"a blueprint version that does not exist", []string{`DELETE FROM self_service_blueprint_versions`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			req := storedRow(t, &h)
			s := create(name)
			s.Request = change(t, &h, move(&req, selfservice.StateFailed))
			submit(t, &h, reserving(s, "held"))

			if err := h.CheckStaged(t.Context()); err != nil {
				t.Fatalf("check of good rows = %v, want nil", err)
			}

			for _, u := range tc.updates {
				exec(t, &h, u)
			}

			wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
		})
	}
}

// storedRow stores a create with a quota scope, and checks that its rows pass.
func storedRow(t *testing.T, h *Harness) selfservice.Request {
	t.Helper()

	s := create(name)
	s.Request.QuotaKeys = []quota.Key{unitsKey(Ours)}
	req, _ := submit(t, h, s)

	if len(req.QuotaKeys) != 1 || req.QuotaKeys[0] != unitsKey(Ours) {
		t.Fatalf("Submit() quota keys = %v, want %v", req.QuotaKeys, unitsKey(Ours))
	}

	if err := h.CheckStaged(t.Context()); err != nil {
		t.Fatalf("check of good rows = %v, want nil", err)
	}

	return req
}

// testInFlightIndex writes a second revision in flight with no store. The
// unique index is a layer of its own.
func testInFlightIndex(t *testing.T, h *Harness) {
	t.Helper()

	submit(t, h, create(name))

	err := h.Apply(t.Context(), `INSERT INTO self_service_revisions (request_id, number, origin, state, operation,
blueprint_version, git_commit, job_id, job_version, submitted_by, agent, reason, reservation_id, key_id, deadline_at_ms,
document_json, record_json, created_at_ms, updated_at_ms)
SELECT request_id, 2, origin, 'queued', operation, blueprint_version, git_commit, job_id, job_version, submitted_by,
agent, reason, reservation_id, key_id, deadline_at_ms, document_json, record_json, created_at_ms, updated_at_ms
FROM self_service_revisions`)
	if err == nil {
		t.Error("the table took a second revision in flight of one request")
	}
}

// testUnitIndex gives one unit to two requests with no store.
func testUnitIndex(t *testing.T, h *Harness) {
	t.Helper()

	submit(t, h, create(name))
	submit(t, h, create("second"))

	err := h.Apply(t.Context(), requests+`unit_tool = 'opentofu', unit_id = 'ws-1', unit_revision = 1`)
	if err == nil {
		t.Error("the table took one unit for two requests")
	}

	for _, update := range []string{
		"unit_tool = 'opentofu', unit_id = 'ws-1', unit_revision = 0 WHERE name = 'second'",
		"unit_tool = 'opentofu', unit_id = 'ws-1', unit_revision = 2 WHERE name = 'second'",
		"unit_revision = 1 WHERE name = 'second'",
	} {
		if err = h.Apply(t.Context(), requests+update); err == nil {
			t.Errorf("the table took %s", update)
		}
	}
}

// runAppliedRows proves that no reader shows an applied revision that does not
// say how it was applied, and that no restore brings one back.
func runAppliedRows(t *testing.T, newHarness Factory) {
	t.Helper()

	const record = `{"decision":{"effect":"allow"}`

	for _, tc := range []struct{ name, update string }{
		{"an applied revision with no facts", revisions + `record_json = '` + record + `}'`},
		{"an applied revision with empty facts", revisions + `record_json = '` + record + `,"applied":{}}'`},
		{"facts with an unknown credential", revisions + `record_json = replace(record_json, '"trust-token"', '"ci"')`},
		{"facts with no subject", revisions + `record_json = replace(record_json, '"subject":"ci",', '')`},
		{"facts with an origin", revisions + `record_json = replace(record_json, '"subject"', '"origin":"job","subject"')`},
		{"a subject that is not in its safe form", revisions + `record_json = replace(record_json, '"subject":"ci"', '"subject":"c\ni"')`},
		{"facts and a cause for none", revisions + `record_json = replace(record_json, '{"applied"', '{"applyCause":"facts-missing","applied"')`},
		{"a cause and an apply with no fact", revisions + `record_json = '` + record + `,"applied":{},"applyCause":"facts-missing"}'`},
		{"a cause and a version that it does not keep", revisions + `record_json = '` + record + `,"applied":{"version":"sv-1"},"applyCause":"facts-missing"}'`},
		{"a subject with only the first quote", revisions + `record_json = replace(record_json, '"subject":"ci"', '"subject":"\"ci"')`},
		{"a cause that is not in the list", revisions + `record_json = '` + record + `,"applyCause":"the disk is full"}'`},
		{"a cause of a failed revision", revisions + `state = 'failed', record_json = '` + record + `,"applyCause":"facts-missing"}'`},
		{"a bootstrap administrator with a stored token", revisions + `record_json = replace(record_json, '"principalKind":"workload"', '"bootstrap":true')`},
		{"facts of a failed revision", revisions + `state = 'failed'`},
		{
			"no state write of another job",
			revisions + `record_json = '` + record + `,"applied":{"job":"job-2","noWrite":true}}'`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			req := storedRow(t, &h)
			change(t, &h, move(&req, selfservice.StateApplied))

			if err := h.CheckStaged(t.Context()); err != nil {
				t.Fatalf("CheckStaged(an applied revision) = %v, want nil", err)
			}

			exec(t, &h, tc.update)

			_, err := h.Requests(nil).Revision(t.Context(), req.ID, 1)
			wantErr(t, "Revision()", err, h.Corrupt)
			wantErr(t, "CheckStaged()", h.CheckStaged(t.Context()), backup.ErrCorrupt)
		})
	}
}
