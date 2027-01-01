package shredcarry_test

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/shredcarry"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestEntriesReplaceAHostileNamespaceName sends names that no person could write
// straight to the entries of the removed content, as if the import of a backup
// did not check them.
func TestEntriesReplaceAHostileNamespaceName(t *testing.T) {
	t.Parallel()

	at := time.Unix(1, 0)

	for name, value := range map[string]string{
		"line break":     "acme\nroot",
		"200000 bytes":   strings.Repeat("a", 200_000),
		"escape":         "acme\x1b[2J",
		"right to left":  "acme" + string(rune(0x202e)),
		"no name":        "",
		"server scope":   "@server",
		"a namespace ID": "ns-!",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			unit := history.Unit{Namespace: namespace.Name(value), Tool: "pulumi", ID: "stk-1"}
			item := history.ItemRef{Unit: unit, Kind: "log", Item: "item-1"}
			redaction := history.Redaction{
				ID:        "rdx-1",
				Item:      item,
				At:        time.Time{},
				By:        history.Actor{Subject: "", TokenID: "", JobID: ""},
				Reason:    "",
				Cause:     "",
				ItemKey:   "",
				AuditHash: "",
				Blobs:     nil,
				KeyBlobs:  nil,
				Targets:   nil,
			}

			for entry, object := range map[string]string{
				"stopped":   shredcarry.Stopped{ID: "rdx-1", Item: item, NoTarget: false}.Entry("", at).Object,
				"no target": shredcarry.Stopped{ID: "rdx-1", Item: item, NoTarget: true}.Entry("", at).Object,
				"purged":    backup.PurgedAgainEntry("", unit, "tmb-1", at).Object,
				"redacted":  backup.RedactedAgainEntry("", redaction, at).Object,
			} {
				if !strings.Contains(object, "of namespace (name not valid)") ||
					value != "" && strings.Contains(object, value) {
					t.Errorf("object of the %s entry = %.200q, want no such name", entry, object)
				}
			}
		})
	}
}
