package jobtest

import (
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ArtifactSeed names what SeedArtifacts stored: the namespace that holds it,
// the stored plan, and the log chunks that it appended.
type ArtifactSeed struct {
	Namespace namespace.Name
	Plan      job.PlanRef
	Chunks    int
}

// SeedArtifacts stores one plan and the chunks of one log through the recorder
// of h, as the server does: the content is sealed, and the store keeps the
// size and the MD5 of the sealed bytes. A backup suite uses it to fill a
// database and a blob store with the plan blobs and the log blobs that a
// backup must copy.
func SeedArtifacts(t *testing.T, h RecorderHarness) ArtifactSeed {
	t.Helper()

	f := setUp(t, h.Harness)

	plan := putPlan(t, h, openPlan(t, h, f, ""))

	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	chunks := []string{"first chunk of the log\n", "second chunk of the log\n"}
	for seq, content := range chunks {
		mustAppend(t, h, a, seq, content)
	}

	return ArtifactSeed{Namespace: f.fence.Namespace, Plan: plan, Chunks: len(chunks)}
}

// SeedReplacedLog stores a closed log of two chunks through the recorder of h,
// replaces it with a version that holds text and redacts the first version, as
// the redaction of a log does. redactions is the redaction store of the same
// database. It returns the ID of the new version, and a function that replaces
// and redacts the current version again and returns the ID of the next one.
func SeedReplacedLog(
	t *testing.T, h RecorderHarness, redactions job.RedactionStore, text string,
) (string, func(t *testing.T, text string) string) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")

	mustBegin(t, h, a, stepPrepare)
	mustAppend(t, h, a, 0, "first chunk of the log\n")
	mustAppend(t, h, a, 1, "second chunk of the log\n")
	mustEnd(t, h, a, stepPrepare, 0)

	blobs, err := job.NewArtifactBlobs(h.Blobs, noRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	artifacts, err := job.NewArtifactStore(job.ArtifactStoreConfig{
		Records: h.Records, Redactions: redactions, Jobs: h.Jobs, Blobs: blobs, Sealer: h.Sealer,
		Namespaces: h.Namespaces, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	unit := jobOf(t, h.Harness, a.Claim.Job).Spec.Unit
	l := &replacedLog{
		artifacts: artifacts, fence: f.fence,
		unit:    history.Unit{Namespace: unit.Namespace(), Tool: unit.Tool(), ID: unit.UnitID()},
		current: *stepsOf(t, h, a)[0].Log,
	}

	return l.replace(t, text), l.replace
}

// replacedLog is the log of an ended step that SeedReplacedLog made.
type replacedLog struct {
	artifacts *job.ArtifactStores
	fence     namespace.Fence
	unit      history.Unit
	current   job.LogRef
}

// replace writes a new version of the log that holds text, redacts the version
// that it replaces and returns the ID of the new version.
func (l *replacedLog) replace(t *testing.T, text string) string {
	t.Helper()

	old := l.current

	next, err := l.artifacts.ReplaceLog(t.Context(), job.LogReplacement{
		Namespace: l.fence.Namespace, Fence: l.fence, From: old.ID, Body: strings.NewReader(text),
		By: redactionStoreSubject,
	})
	if err != nil {
		t.Fatalf("ReplaceLog(%s) = %v", old.ID, err)
	}

	item := job.LogItem(l.unit, old.ID)

	_, err = l.artifacts.Redact(t.Context(), history.Redaction{
		At: time.Now().UTC(), Item: item, ID: history.NewRedactionID(),
		By:     history.Actor{Subject: redactionStoreSubject, TokenID: redactionStoreToken, JobID: ""},
		Reason: "a token in the log", Cause: history.CauseRequest, ItemKey: old.ItemKey, AuditHash: "", Blobs: nil,
		KeyBlobs: nil, Targets: nil,
	}, nil, redactionStoreEntry(item), l.fence)
	if err != nil {
		t.Fatalf("Redact(%s) = %v", old.ID, err)
	}

	l.current = next

	return next.ID
}

// LogText returns the content of the log version of the namespace ns through
// the reader of h.
func LogText(t *testing.T, h RecorderHarness, ns namespace.Name, version string) string {
	t.Helper()

	rc, err := h.Reader.OpenLog(t.Context(), ns, version)
	if err != nil {
		t.Fatalf("OpenLog(%s) = %v", version, err)
	}

	data, err := io.ReadAll(rc)
	if closeErr := rc.Close(); err != nil || closeErr != nil {
		t.Fatalf("read log %s: %v, close: %v", version, err, closeErr)
	}

	return string(data)
}
