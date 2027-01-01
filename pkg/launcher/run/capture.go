package run

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/internal/pulumidiag"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// capturePreview keeps the document out of the log even if the earlier
// start check missed it. No path from here can supply an unmarked plan.
func (r *phaseRun) capturePreview(
	ctx context.Context,
	step *protocol.Step,
	cmd *exec.Cmd,
	log launcher.Masker,
) (stepResult, bool) {
	k, err := newKeptOutput(r.cfg.WorkDir)
	if err != nil {
		return stepResult{exitCode: -1, reason: "the launcher could not create the preview file", unstored: nil}, false
	}
	defer closeQuietly(k.file)
	pr, pw, err := os.Pipe()
	if err != nil {
		return stepResult{exitCode: -1, reason: "the launcher could not make the error pipe", unstored: nil}, false
	}
	r.note(log, "the launcher keeps the standard output of the preview out of the log")
	// Defense in depth: the check in execStarted precedes file setup and
	// the first log write. A retry of that write can outlast the claim or phase.
	if reason := r.startRefusal(ctx, step, log); reason != "" {
		r.closeFile(pw)
		r.closeFile(pr)
		return stepResult{exitCode: -1, reason: reason, unstored: nil}, false
	}
	done := make(chan error, 1)
	go func() { done <- pump(pr, log) }()
	cmd.Stderr = pw
	res, ran := r.execPiped(ctx, step, cmd, log, k)
	r.closeFile(pw)
	timer := time.AfterFunc(pumpWait, func() { r.closeFile(pr) })
	err = <-done
	timer.Stop()
	r.closeFile(pr)
	if !ran || r.isLost() {
		return res, ran
	}
	reason := r.previewReason(k, log)
	if err != nil {
		reason = "the launcher could not log the error output"
	}
	if !r.isLost() {
		r.note(log, reason)
	}
	if res.reason == "" {
		res.reason = reason
	}
	return res, ran
}

func (r *phaseRun) previewReason(k *keptOutput, log launcher.Masker) string {
	if err := k.check("plan-display"); err != nil {
		if k.ended && !k.large && !k.full && k.size == 0 {
			return "the step wrote no output"
		}
		return err.Error()
	}
	report, ok := pulumidiag.Read(io.NewSectionReader(k.file, 0, k.size))
	switch {
	case !ok:
		return "the output is not a readable Pulumi preview"
	case r.endReason() == claimLostReason:
		return claimLostReason
	case log.Mask([]byte(report.Lines)) != nil:
		return "the launcher could not log the preview messages"
	case report.Failed:
		return "the Pulumi preview has an error diagnostic"
	default:
		return "the launcher cannot store a Pulumi preview until it can mark secrets"
	}
}
