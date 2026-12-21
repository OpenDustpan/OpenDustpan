package dustpan_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestUnlockedWriteLimitsOverEncryptedState(t *testing.T) {
	t.Parallel()

	const start = `{"version":4,"serial":3,"lineage":"l1","outputs":{},"resources":[{"type":"t","name":"canary","instances":[`
	var instances strings.Builder
	for i := range workspace.MaxRollbackInstances + 1 {
		if i != 0 {
			instances.WriteByte(',')
		}
		instances.WriteString(`{"index_key":` + strconv.Itoa(i) + `}`)
	}

	for _, tc := range []struct {
		name  string
		state string
		want  error
	}{
		{"depth", start + `{"attributes":{"x":` + strings.Repeat("[", workspace.MaxStateDepth) +
			"0" + strings.Repeat("]", workspace.MaxStateDepth) + `}}]}]}`, workspace.ErrStateBound},
		{"instances", start + instances.String() + `]}]}`, workspace.ErrTooManyResources},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := setupJobGate(t, func(*sqlite.Store) (time.Time, []dustpan.Option) {
				return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil
			})
			const path = "/tofu/state/acme/web"
			const seed = `{"meta":{},"encrypted_data":"x","encryption_version":"v0","lineage":"l1","serial":2}`
			if status, body := tofuDoPath(t, g.f, http.MethodPost, path, seed); status != http.StatusOK {
				t.Fatalf("seed encrypted state = %d, %s", status, body)
			}

			checkWriteLimitError(t, g, tc.state, tc.want)
			checkWriteLimitRefusal(t, g, path, tc.state)
		})
	}
}

func writeLimitAudit(t *testing.T, f fixture) []deniedEntryWire {
	t.Helper()

	status, body := f.do(t, http.MethodGet, "/api/audit/entries?organization=acme&pageSize=100", adminToken, "")
	if status != http.StatusOK || strings.Contains(body, "canary") {
		t.Fatalf("audit status %d, want 200 without state data", status)
	}
	var list struct {
		Entries []deniedEntryWire `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	return list.Entries
}

func writeLimitVersionCount(t *testing.T, g gateEnv) int {
	t.Helper()

	id := workspace.ID(g.wsID)
	pending, err := g.f.store.CountPendingStateVersions(t.Context(), id)
	if err != nil || pending != 0 {
		t.Fatalf("pending versions = %d, %v, want zero", pending, err)
	}

	_, total, err := g.f.store.ListStateVersions(t.Context(), id, workspace.Page{Limit: 1, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func checkWriteLimitError(t *testing.T, g gateEnv, state string, want error) {
	t.Helper()

	change, err := g.f.srv.Workspaces().ReadWriteChange(t.Context(), workspace.ID(g.wsID), []byte(state))
	if !errors.Is(err, want) || change.Current != "" || change.Encrypted || change.Removed != nil ||
		change.Resources != 0 {
		t.Errorf("ReadWriteChange = %+v, %v, want no facts and %v", change, err, want)
	}
}

func checkWriteLimitRefusal(t *testing.T, g gateEnv, path, state string) {
	t.Helper()

	current := "/api/v2/workspaces/" + g.wsID + "/current-state-version"
	before := g.dataID(t, current)
	total := writeLimitVersionCount(t, g)
	count := len(writeLimitAudit(t, g.f))
	status, body := tofuDoPath(t, g.f, http.MethodPost, path, state)
	const want = "The server refused this state version, so resources may exist that no stored state records. " +
		"Run `tofu state push` again after the cause of the refusal is gone. " +
		"The server could not read the state that this write changes, so the write is refused. (error gate.limit)\n"
	if status != http.StatusForbidden || body != want {
		t.Errorf("write = %d, %.300q, want 403 and gate.limit", status, body)
	}
	entries := writeLimitAudit(t, g.f)
	if len(entries) != count+1 {
		t.Fatalf("audit count = %d, want %d", len(entries), count+1)
	}
	wantEntry := deniedEntryWire{
		Subject: "admin",
		Action:  "unit:write-unlocked",
		Object:  "opentofu:acme/web",
		Outcome: "denied",
		Reason:  "state.write refused with gate.limit on POST /tofu/state/{namespace}/{workspace}",
	}
	if entries[0] != wantEntry {
		t.Errorf("new entry = %+v, want %+v", entries[0], wantEntry)
	}
	if after := writeLimitVersionCount(t, g); after != total {
		t.Errorf("finalized versions = %d, want %d", after, total)
	}
	if after := g.dataID(t, current); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}
}
