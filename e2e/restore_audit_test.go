//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// restoreAuditChange is one change of an audit entry.
type restoreAuditChange struct {
	Key string `json:"key"`
	New string `json:"new"`
}

// restoreAuditEntry is the part of an audit entry that the restore checks
// read.
type restoreAuditEntry struct {
	Action  string               `json:"action"`
	Kind    string               `json:"kind"`
	Outcome string               `json:"outcome"`
	Version string               `json:"version"`
	Changes []restoreAuditChange `json:"changes"`
}

// restoreAuditWant is what the audit entry of one restore must hold. A gate
// prefix that is not empty is the prefix of the decision record of the
// state.write gates; an empty prefix means that the entry has no
// gate-decision change.
type restoreAuditWant struct {
	org, from, version, gatePrefix string
}

// checkRestoreAudit proves that the audit log of want.org holds exactly one
// change entry of unit:write for the restore of want.from into want.version,
// with the gate decision that want names. read sends the GET of the audit
// list with the token of the caller.
func checkRestoreAudit(
	t *testing.T, read func(path string) (int, string, error), want restoreAuditWant,
) {
	t.Helper()

	path := "/api/audit/entries?organization=" + url.QueryEscape(want.org) + "&pageSize=200"

	status, body, err := read(path)
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v: %s", path, status, err, body)
	}

	var doc struct {
		Entries []restoreAuditEntry `json:"entries"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the audit list: %v", err)
	}

	found := 0

	for _, e := range doc.Entries {
		changes := changesOf(e)
		if e.Action != "unit:write" || changes["restored-from"] != want.from || e.Version != want.version {
			continue
		}

		found++

		checkRestoreAuditEntry(t, e, changes, want)
	}

	if found != 1 {
		t.Fatalf("restore entries of %s into %s = %d, want 1", want.from, want.version, found)
	}
}

// changesOf returns the new value of each change of e by its key.
func changesOf(e restoreAuditEntry) map[string]string {
	changes := map[string]string{}
	for _, c := range e.Changes {
		changes[c.Key] = c.New
	}

	return changes
}

// checkRestoreAuditEntry fails t unless e is a change with the outcome
// success that names the new version and the gate decision of want.
func checkRestoreAuditEntry(t *testing.T, e restoreAuditEntry, changes map[string]string, want restoreAuditWant) {
	t.Helper()

	if e.Kind != "change" || e.Outcome != "success" || changes["state-version"] != want.version {
		t.Fatalf("restore entry = %+v, want a change with the outcome success", e)
	}

	decision, ok := changes["gate-decision"]

	if want.gatePrefix != "" && !strings.HasPrefix(decision, want.gatePrefix) {
		t.Fatalf("restore entry gate-decision = %q, want a record %s...", decision, want.gatePrefix)
	}

	if want.gatePrefix == "" && ok {
		t.Fatalf("restore entry gate-decision = %q, want none", decision)
	}
}
