package job_test

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
)

// TestClaimerWithGateAndNoDenialAuditRefused proves that a claimer that holds
// the apply gate and has no denial auditor cannot be built: the constructor
// returns ErrInvalid and no claimer. A gate with an auditor builds. A claimer
// with an auditor and no gate is refused too.
func TestClaimerWithGateAndNoDenialAuditRefused(t *testing.T) {
	t.Parallel()

	gate := &recordingGate{err: nil, mu: sync.Mutex{}, calls: 0}
	audit := &denialLog{err: nil, mu: sync.Mutex{}, entries: nil}

	var empty job.Job

	build := func(gate job.ApplyClaimGate, denials job.DenialAuditor) (*job.DurableClaimer, error) {
		return job.NewApplyClaimer(job.ApplyClaimerConfig{
			Jobs: &gateJobs{Store: nil, job: empty}, Operations: nil,
			Namespaces: gateNamespaces{NamespaceReader: nil}, Gates: jobtest.NoGates{}, Gate: gate, Denials: denials,
		})
	}

	claimer, err := build(gate, nil)
	if !errors.Is(err, job.ErrInvalid) || claimer != nil {
		t.Fatalf("claimer with a gate and no auditor = %v, %v; want ErrInvalid and no claimer", claimer, err)
	}

	claimer, err = build(nil, audit)
	if !errors.Is(err, job.ErrInvalid) || claimer != nil {
		t.Fatalf("claimer with an auditor and no gate = %v, %v; want ErrInvalid and no claimer", claimer, err)
	}

	claimer, err = build(gate, audit)
	if err != nil || claimer == nil {
		t.Fatalf("claimer with a gate and an auditor = %v, %v; want a claimer", claimer, err)
	}
}

// TestRecorderWithGateAndNoDenialAuditRefused proves that a recorder with no
// denial auditor cannot be built: NewRecorder returns ErrInvalid and no
// recorder, so each denied apply of a recorder has its audit entry. A recorder
// with an auditor builds.
func TestRecorderWithGateAndNoDenialAuditRefused(t *testing.T) {
	t.Parallel()

	artifacts, err := job.NewArtifactBlobs(gateBlobs{Store: nil}, gateRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	var empty job.Job

	build := func(denials job.DenialAuditor) (*job.DurableRecorder, error) {
		return job.NewRecorder(job.RecorderConfig{
			Store: &gateWrites{RecordStore: nil, mu: sync.Mutex{}, writes: 0}, Jobs: &gateJobs{Store: nil, job: empty},
			Blobs: artifacts, Sealer: gateSealer{ItemSealer: nil}, Namespaces: gateNamespaces{NamespaceReader: nil},
			Retention: history.RetentionSettings{Plan: history.MinRetention, JobLog: history.MinRetention},
			ApplyGate: &recordingGate{err: nil, mu: sync.Mutex{}, calls: 0}, DenialAudit: denials, Now: time.Now,
			Log: slog.New(slog.DiscardHandler),
		})
	}

	recorder, err := build(nil)
	if !errors.Is(err, job.ErrInvalid) || recorder != nil {
		t.Fatalf("recorder with no auditor = %v, %v; want ErrInvalid and no recorder", recorder, err)
	}

	recorder, err = build(&denialLog{err: nil, mu: sync.Mutex{}, entries: nil})
	if err != nil || recorder == nil {
		t.Fatalf("recorder with an auditor = %v, %v; want a recorder", recorder, err)
	}
}
