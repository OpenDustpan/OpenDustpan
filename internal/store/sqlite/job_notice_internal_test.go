package sqlite

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestJobNoticeNeedsALiveValidNamespace sends a notification of a job straight
// to the append of the adapter, as if every check of the job store had passed
// it. A name that no live namespace has, and a namespace row with a damaged ID,
// give an error and no row.
func TestJobNoticeNeedsALiveValidNamespace(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	q := db.New(s.conn)
	n := notify.Notification{
		ID: "ntf-1", Type: notify.JobFailed, Scope: notify.ServerScope(), Object: "opentofu:acme/network",
		ObjectID: "ws-1", Subject: "", Agent: "", Severity: notify.SeverityWarning, Summary: "x", Links: nil,
		Attributes: nil, Recipients: nil, DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
	}

	if err := appendJobNotice(t.Context(), q, "acme", n); !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("append in no namespace = %v, want ErrNotFound", err)
	}

	ns := denialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create the namespace: %v", err)
	}

	const damage = "UPDATE namespaces SET id = 'ns-bad id' WHERE id = ?"
	if _, err := s.conn.ExecContext(t.Context(), damage, string(ns.ID)); err != nil {
		t.Fatalf("damage the ID: %v", err)
	}

	if err := appendJobNotice(t.Context(), q, "acme", n); !errors.Is(err, notify.ErrInvalid) {
		t.Errorf("append with a damaged namespace ID = %v, want ErrInvalid", err)
	}

	var rows int

	err := s.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM notifications").Scan(&rows)
	if err != nil || rows != 0 {
		t.Errorf("stored notifications = %d (%v), want none", rows, err)
	}
}
