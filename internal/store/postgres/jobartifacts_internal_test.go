package postgres

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// planBodyJSON returns the stored body of a plan with the given parts.
func planBodyJSON(id, parts string) string {
	return fmt.Sprintf(`{"id":%q,"itemKey":"ik-1","stateVersion":"sv-1","parts":%s,`+
		`"createdAt":"2026-10-21T09:00:00Z","expiresAt":"2027-10-21T09:00:00Z","redactedAt":"0001-01-01T00:00:00Z"}`,
		id, parts)
}

// artifactHash is a SHA-256 in hexadecimal.
const artifactHash = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

// stagedPlanCases lists the bodies of a plan row that a restore must refuse.
func stagedPlanCases() []struct{ name, body string } {
	part := func(kind, hash string, size int) string {
		return fmt.Sprintf(`[{"kind":%q,"size":%d,"sha256":%q,"secret":false}]`, kind, size, hash)
	}

	return []struct{ name, body string }{
		{"a body that is not JSON", `not json`},
		{"a body of another plan", planBodyJSON("pln-other", part("plan-display", artifactHash, 1))},
		{"a plan with three parts", planBodyJSON("pln-1", `[`+
			strings.Repeat(`{"kind":"plan-display","size":1,"sha256":"`+artifactHash+`","secret":false},`, 2)+
			`{"kind":"plan-apply","size":1,"sha256":"`+artifactHash+`","secret":true}]`)},
		{"a part of an unknown kind", planBodyJSON("pln-1", part("other", artifactHash, 1))},
		{"a part with a hash that is not a SHA-256", planBodyJSON("pln-1", part("plan-display", "xyz", 1))},
		{
			"a part with an upper case hash",
			planBodyJSON("pln-1", part("plan-display", strings.ToUpper(artifactHash), 1)),
		},
		{"a part with a negative size", planBodyJSON("pln-1", part("plan-display", artifactHash, -1))},
		{"a part above the size limit", planBodyJSON("pln-1", part("plan-display", artifactHash, job.MaxPlanPart+1))},
		{"a plan with one kind twice", planBodyJSON("pln-1", `[`+
			`{"kind":"plan-display","size":1,"sha256":"`+artifactHash+`","secret":false},`+
			`{"kind":"plan-display","size":1,"sha256":"`+artifactHash+`","secret":false}]`)},
	}
}

// planBodyEnd is the end of the retention period that planBodyJSON gives.
func planBodyEnd() int64 { return time.Date(2027, time.October, 21, 9, 0, 0, 0, time.UTC).UnixMilli() }

// insertJobRow inserts the job job-1 of the namespace acme with the body body.
func insertJobRow(t *testing.T, s *Store, body string) {
	t.Helper()

	insert := `INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms)
SELECT 'job-1', n.id, 'unit-1', 1, 'failed', '', 0, FALSE, '', '', 1, $1, 1, 1
FROM namespaces AS n WHERE n.name = 'acme'`
	if _, err := s.pool.Exec(t.Context(), insert, body); err != nil {
		t.Fatalf("insert the job: %v", err)
	}
}

// insertPlanRow inserts a row of a plan in the namespace acme.
func insertPlanRow(t *testing.T, s *Store, body string, expiresMs int64) {
	t.Helper()

	_, err := s.pool.Exec(
		t.Context(),
		`INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
VALUES ('pln-1', (SELECT id FROM namespaces WHERE name = 'acme'), 'job-1', $1, 1, $2)`,
		body, expiresMs,
	)
	if err != nil {
		t.Fatalf("insert plan row: %v", err)
	}
}

// TestCheckStagedJobArtifacts proves the restore check of the plan, log and
// chunk rows: it accepts the rows that the store wrote, and it refuses a plan
// body that the store would not have written.
func TestCheckStagedJobArtifacts(t *testing.T) {
	t.Parallel()

	good := planBodyJSON("pln-1", `[{"kind":"plan-display","size":1,"sha256":"`+artifactHash+`","secret":false}]`)

	t.Run("a plan that the store wrote passes", func(t *testing.T) {
		t.Parallel()

		s := openForSavedViews(t)
		seedItemKey(t, s)
		insertJobRow(t, s, `{}`)
		insertPlanRow(t, s, good, planBodyEnd())

		if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})

	for _, tc := range stagedPlanCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedItemKey(t, s)
			insertJobRow(t, s, `{}`)
			insertPlanRow(t, s, tc.body, planBodyEnd())

			err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestCheckStagedJobArtifactsRefusesAWrongEnd proves that a row whose end of the
// retention period differs from its record is corrupt. The server would keep such an item
// for ever.
func TestCheckStagedJobArtifactsRefusesAWrongEnd(t *testing.T) {
	t.Parallel()

	part := `[{"kind":"plan-display","size":1,"sha256":"` + artifactHash + `","secret":false}]`
	good, reserved := planBodyJSON("pln-1", part), planBodyJSON("pln-1", `[]`)
	redacted := strings.Replace(good, `"redactedAt":"0001`, `"redactedAt":"2026`, 1)

	for name, tc := range map[string]struct {
		body  string
		endMs int64
		want  error
	}{
		"no end":                      {good, 0, backup.ErrCorrupt},
		"a late end":                  {good, planBodyEnd() + 1, backup.ErrCorrupt},
		"an early end":                {good, planBodyEnd() - 1, backup.ErrCorrupt},
		"a reserve with an end":       {reserved, planBodyEnd(), backup.ErrCorrupt},
		"a redacted plan with an end": {redacted, planBodyEnd(), backup.ErrCorrupt},
		"a reserve":                   {reserved, 0, nil},
		"a redacted plan":             {redacted, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedItemKey(t, s)
			insertJobRow(t, s, `{}`)
			insertPlanRow(t, s, tc.body, tc.endMs)

			if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestCheckStagedJobArtifactsReadsAJobWithManyLogs proves that the check of a healthy job
// with thousands of log versions passes, and that it still finds the one wrong row. A
// query that repeats the job body for each log version runs out of memory here.
func TestCheckStagedJobArtifactsReadsAJobWithManyLogs(t *testing.T) {
	t.Parallel()

	const versions = 4000

	s := openForSavedViews(t)
	seedItemKey(t, s)

	earlier := make([]string, 0, versions)
	for i := range versions {
		earlier = append(earlier, fmt.Sprintf(
			`{"id":"jlv-%05d","sha256":%q,"replacedBy":%q,"expiresAt":"2027-01-01T00:00:00Z","redactedAt":"0001-01-01T00:00:00Z"}`,
			i,
			artifactHash,
			artifactHash,
		))
	}

	body := `{"phases":[{"steps":[{"name":"plan","earlier":[` + strings.Join(earlier, ",") + `]}]}]}`
	endMs := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

	insertJobRow(t, s, body)

	insertLogs := `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
SELECT 'jlv-' || lpad(g::text, 5, '0'), n.id, 'job-1', 0, 'plan', 1, 1, $1
FROM namespaces AS n, generate_series(0, $2::int - 1) AS g`
	if _, err := s.pool.Exec(t.Context(), insertLogs, endMs, versions); err != nil {
		t.Fatalf("insert the log versions: %v", err)
	}

	if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); err != nil {
		t.Fatalf("check of a healthy job = %v, want nil", err)
	}

	wrong := `UPDATE job_logs SET expires_at_ms = 0 WHERE id = $1`
	if _, err := s.pool.Exec(t.Context(), wrong, fmt.Sprintf("jlv-%05d", versions-1)); err != nil {
		t.Fatalf("change the last log version: %v", err)
	}

	if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check with a wrong row = %v, want ErrCorrupt", err)
	}
}

// TestCheckStagedJobArtifactsRefusesALogWithNoJobID proves that a log version with an
// empty job ID is corrupt. The walk over the job IDs does not see such a row.
func TestCheckStagedJobArtifactsRefusesALogWithNoJobID(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedItemKey(t, s)

	insert := `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
SELECT 'jlv-1', n.id, '', 0, 'plan', 1, 1, 0 FROM namespaces AS n`
	if _, err := s.pool.Exec(t.Context(), insert); err != nil {
		t.Fatalf("insert the log version: %v", err)
	}

	if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}
}

// storeWithJobRow returns a store with the namespaces acme and other, the job job-1 of acme
// with the body body, and the row of the statement insert.
func storeWithJobRow(t *testing.T, body, insert string) *Store {
	t.Helper()

	s := openForSavedViews(t)
	seedItemKey(t, s)
	createOtherNamespace(t, s)

	insertJobRow(t, s, body)

	if _, err := s.pool.Exec(t.Context(), insert); err != nil {
		t.Fatalf("insert the row: %v", err)
	}

	return s
}

// TestCheckStagedJobArtifactsRefusesAnotherNamespace proves that a plan, a step log and a
// proxy log in another namespace than their job are corrupt, with an end that is right.
// The same rows in the namespace of the job pass.
func TestCheckStagedJobArtifactsRefusesAnotherNamespace(t *testing.T) {
	t.Parallel()

	const (
		ref  = `{"id":"jlv-1","expiresAt":"2027-01-01T00:00:00Z","redactedAt":"0001-01-01T00:00:00Z"}`
		logs = `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
SELECT 'jlv-1', n.id, 'job-1', 0, '%s', 1, 1, %d FROM namespaces AS n WHERE n.name = '%s'`
		plans = `INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
SELECT 'pln-1', n.id, 'job-1', '%s', 1, %d FROM namespaces AS n WHERE n.name = '%s'`
	)

	endMs := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	plan := planBodyJSON("pln-1", `[{"kind":"plan-display","size":1,"sha256":"`+artifactHash+`","secret":false}]`)

	for name, tc := range map[string]struct {
		body   string
		insert func(ns string) string
	}{
		"a plan": {`{}`, func(ns string) string { return fmt.Sprintf(plans, plan, planBodyEnd(), ns) }},
		"a step log": {
			`{"phases":[{"steps":[{"name":"plan","log":` + ref + `}]}]}`,
			func(ns string) string { return fmt.Sprintf(logs, "plan", endMs, ns) },
		},
		"a proxy log": {
			`{"phases":[{"proxyLogs":[{"log":` + ref + `}]}]}`,
			func(ns string) string { return fmt.Sprintf(logs, job.ProxyLogStep, endMs, ns) },
		},
	} {
		for ns, want := range map[string]error{"acme": nil, "other": backup.ErrCorrupt} {
			t.Run(name+" in "+ns, func(t *testing.T) {
				t.Parallel()

				s := storeWithJobRow(t, tc.body, tc.insert(ns))

				if err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s)); !errors.Is(err, want) {
					t.Fatalf("check = %v, want %v", err, want)
				}
			})
		}
	}
}

// TestCheckStagedJobArtifactsRefusesAMissingJob proves that a plan and a log version whose
// job is not in the backup are corrupt, with rows that are right in all other points.
func TestCheckStagedJobArtifactsRefusesAMissingJob(t *testing.T) {
	t.Parallel()

	for rowID, insert := range map[string]func(t *testing.T, s *Store){
		"pln-1": func(t *testing.T, s *Store) {
			t.Helper()
			insertPlanRow(t, s, planBodyJSON("pln-1", `[]`), 0)
		},
		"jlv-1": func(t *testing.T, s *Store) {
			t.Helper()

			row := `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
SELECT 'jlv-1', n.id, 'job-1', 0, 'plan', 1, 1, 0 FROM namespaces AS n`
			if _, err := s.pool.Exec(t.Context(), row); err != nil {
				t.Fatalf("insert the log version: %v", err)
			}
		},
	} {
		t.Run(rowID, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedItemKey(t, s)
			insert(t, s)

			err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check with no job = %v, want ErrCorrupt", err)
			}

			// This check refuses the row alone, without the check of the retention period.
			err = checkStagedJobNamespaces(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check of the namespaces = %v, want ErrCorrupt", err)
			}

			if !strings.Contains(fmt.Sprint(err), fmt.Sprintf("the first is %q", rowID)) {
				t.Fatalf("check of the namespaces = %v, want the ID %q", err, rowID)
			}

			insertJobRow(t, s, `{}`)

			err = checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s))
			if err != nil {
				t.Fatalf("check with the job = %v, want nil", err)
			}
		})
	}
}

// TestCheckStagedLogExpiriesRefusesAMissingJob proves that the check of the retention
// period refuses a log version with no job alone, without the check of the namespaces.
func TestCheckStagedLogExpiriesRefusesAMissingJob(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedItemKey(t, s)

	row := `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
SELECT 'jlv-1', n.id, 'job-1', 0, 'plan', 1, 1, 0 FROM namespaces AS n`
	if _, err := s.pool.Exec(t.Context(), row); err != nil {
		t.Fatalf("insert the log version: %v", err)
	}

	err := checkStagedLogExpiries(t.Context(), s.pool, currentSchema(t, s))
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}
}

// TestCheckStagedJobArtifactsRefusesAMissingNamespace proves that a plan, a
// log version or a chunk of a namespace that the backup does not hold is
// corrupt. An inner join would skip such a row.
func TestCheckStagedJobArtifactsRefusesAMissingNamespace(t *testing.T) {
	t.Parallel()

	rows := map[string]string{
		"a plan": `INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
VALUES ('pln-1', 'ns-gone', 'job-1', '{}', 1, 0)`,
		"a log version": `INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
VALUES ('jlv-1', 'ns-gone', 'job-1', 0, 'plan', 1, 1, 0)`,
		"a chunk": `INSERT INTO job_log_chunks (log_id, seq, namespace_id, sha256, size, confirmed)
VALUES ('jlv-1', 0, 'ns-gone', 'x', 1, 0)`,
	}

	for what, insert := range rows {
		t.Run(what, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedItemKey(t, s)

			// The foreign key refuses the row, so the test drops the keys in its
			// own schema first.
			for _, stmt := range []string{
				`ALTER TABLE job_plans DROP CONSTRAINT job_plans_namespace_id_fkey`,
				`ALTER TABLE job_logs DROP CONSTRAINT job_logs_namespace_id_fkey`,
				`ALTER TABLE job_log_chunks DROP CONSTRAINT job_log_chunks_namespace_id_fkey`,
				insert,
			} {
				if _, execErr := s.pool.Exec(t.Context(), stmt); execErr != nil {
					t.Fatalf("%s: %v", stmt, execErr)
				}
			}

			err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestStagedChecksRefuseHostileSchema sends schema names that are not valid
// identifiers directly to the staged-row checks. Each check must refuse the
// name before it builds a query.
func TestStagedChecksRefuseHostileSchema(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)

	checks := []struct {
		check func(s *Store, staging string) error
		name  string
	}{
		{name: "item keys", check: func(s *Store, staging string) error {
			return checkStagedItemKeys(t.Context(), s.pool, staging)
		}},
		{name: "job artifacts", check: func(s *Store, staging string) error {
			return checkStagedJobArtifacts(t.Context(), s.pool, staging)
		}},
		{name: "file sets", check: func(s *Store, staging string) error {
			return checkStagedFileSets(t.Context(), s.pool, staging)
		}},
	}

	names := []string{
		"",
		`public"; DROP TABLE namespaces; --`,
		`public".namespaces --`,
		"Public",
		"public.namespaces",
		"1schema",
		"schema name",
		"schema\x00",
		strings.Repeat("a", 64),
	}

	for _, c := range checks {
		for _, name := range names {
			t.Run(c.name+"/"+fmt.Sprintf("%q", name), func(t *testing.T) {
				t.Parallel()

				if err := c.check(s, name); !errors.Is(err, backup.ErrCorrupt) {
					t.Errorf("check(%q) = %v, want ErrCorrupt", name, err)
				}
			})
		}
	}
}

// TestPgIdentQuotes proves that a quote in an identifier stays inside it.
func TestPgIdentQuotes(t *testing.T) {
	t.Parallel()

	cases := []struct{ in, want string }{
		{in: "item_keys", want: `"item_keys"`},
		{in: `a"b`, want: `"a""b"`},
		{in: `x"; DROP TABLE namespaces; --`, want: `"x""; DROP TABLE namespaces; --"`},
	}

	for _, tc := range cases {
		if got := pgIdent(tc.in); got != tc.want {
			t.Errorf("pgIdent(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// TestCheckStagedPlansRefusesAMissingNamespace proves that the check of the plans refuses
// a valid plan of a namespace that the backup does not hold, without the checks before it.
func TestCheckStagedPlansRefusesAMissingNamespace(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedItemKey(t, s)
	for _, stmt := range []string{
		`ALTER TABLE job_plans DROP CONSTRAINT job_plans_namespace_id_fkey`,
		`INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
VALUES ('pln-1', 'ns-gone', 'job-1', '` + planBodyJSON("pln-1", `[]`) + `', 1, 0)`,
	} {
		if _, execErr := s.pool.Exec(t.Context(), stmt); execErr != nil {
			t.Fatalf("%s: %v", stmt, execErr)
		}
	}

	err := checkStagedPlans(t.Context(), s.pool, currentSchema(t, s))
	if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(fmt.Sprint(err), "namespace") {
		t.Fatalf("check = %v, want ErrCorrupt for the namespace", err)
	}
}

// TestCheckStagedLogChunks proves the restore check of the log chunk rows: a
// chunk row must name a log version of its own namespace and have the rules
// of a reserve.
func TestCheckStagedLogChunks(t *testing.T) {
	t.Parallel()

	// chunkWith inserts a confirmed chunk of the log of job-1 with the blob key
	// key.
	chunkWith := func(logID, ns string, seq, size int64, sha, key string) string {
		return fmt.Sprintf(`INSERT INTO job_log_chunks (log_id, seq, namespace_id, sha256, size, confirmed, blob_key)
VALUES ('%s', %d, (SELECT id FROM namespaces WHERE name = '%s'), '%s', %d, 1, '%s')`, logID, seq, ns, sha, size, key)
	}

	attempt := func(logID string, seq int64) string {
		return fmt.Sprintf("job/job-1/log/%s/%08d-jla-x", logID, seq)
	}

	chunk := func(logID, ns string, seq, size int64, sha string) string {
		return chunkWith(logID, ns, seq, size, sha, attempt(logID, seq))
	}

	cases := []struct {
		name, insert string
		ok           bool
	}{
		{name: "a chunk that the store wrote", insert: chunk("jlv-1", "acme", 0, 1, artifactHash), ok: true},
		{
			name:   "a chunk at the limits",
			insert: chunk("jlv-1", "acme", job.MaxLogChunks-1, job.MaxLogChunk, artifactHash), ok: true,
		},
		{name: "a hash that is not a SHA-256", insert: chunk("jlv-1", "acme", 0, 1, "xyz"), ok: false},
		{name: "an upper case hash", insert: chunk("jlv-1", "acme", 0, 1, strings.ToUpper(artifactHash)), ok: false},
		{
			name:   "a size above the chunk limit",
			insert: chunk("jlv-1", "acme", 0, job.MaxLogChunk+1, artifactHash), ok: false,
		},
		{
			name:   "a number at the chunk count limit",
			insert: chunk("jlv-1", "acme", job.MaxLogChunks, 1, artifactHash),
			ok:     false,
		},
		{name: "a log version that does not exist", insert: chunk("jlv-gone", "acme", 0, 1, artifactHash), ok: false},
		{name: "a log version of another namespace", insert: chunk("jlv-1", "other", 0, 1, artifactHash), ok: false},
		{
			name:   "a confirmed chunk with no blob key",
			insert: chunkWith("jlv-1", "acme", 0, 1, artifactHash, ""),
			ok:     false,
		},
		{
			name:   "a blob key of another chunk",
			insert: chunkWith("jlv-1", "acme", 0, 1, artifactHash, attempt("jlv-1", 1)), ok: false,
		},
		{
			name:   "a blob key of another log version",
			insert: chunkWith("jlv-1", "acme", 0, 1, artifactHash, attempt("jlv-2", 0)), ok: false,
		},
		{
			name: "a blob key that leaves the log",
			insert: chunkWith(
				"jlv-1",
				"acme",
				0,
				1,
				artifactHash,
				"job/job-1/log/jlv-1/../x/00000000-jla-x",
			),
			ok: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedItemKey(t, s)
			createOtherNamespace(t, s)
			insertJobRow(t, s, `{}`)
			mustExec(
				t,
				s,
				`INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
VALUES ('jlv-1', (SELECT id FROM namespaces WHERE name = 'acme'), 'job-1', 0, 'plan', 1, 1, 0)`,
			)
			mustExec(t, s, tc.insert)

			err := checkStagedJobArtifacts(t.Context(), s.pool, currentSchema(t, s))
			if tc.ok && err != nil {
				t.Fatalf("check = %v, want nil", err)
			}

			if !tc.ok && !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// createOtherNamespace creates the namespace "other".
func createOtherNamespace(t *testing.T, s *Store) {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                "other",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
}

// mustExec runs one statement on the store.
func mustExec(t *testing.T, s *Store, stmt string) {
	t.Helper()

	if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}
