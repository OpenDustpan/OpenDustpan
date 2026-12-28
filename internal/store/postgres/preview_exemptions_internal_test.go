package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/previewexemption/storetest"
	"opendustpan.org/opendustpan/pkg/audit"
)

// White-box: simulate damaged restores and failed audit storage.
func TestPreviewExemptionStore(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatal("open store")
	}
	t.Cleanup(s.Close)
	gateUnitFixture(t, s)
	ns, err := s.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal("namespace")
	}
	other, err := s.GetNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatal("other namespace")
	}
	exec := func(stmt string) {
		if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal("fixture SQL")
		}
	}
	exec(
		"INSERT INTO principals(id,subject,kind,created_at_ms,updated_at_ms) VALUES ('prn-Writer','writer','person',1,1),('prn-Reader','reader','person',1,1)",
	)
	storetest.Run(
		t,
		storetest.Harness{Store: s.PreviewExemptions(), NS: ns, Other: other, Exec: exec, Audit: func() []audit.Entry {
			listing, err := s.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
			if err != nil {
				t.Fatal("audit list")
			}
			return listing.Entries
		}},
	)
}
