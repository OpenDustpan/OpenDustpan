package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
)

const (
	// RedactMarker is the text that replaces each match of a redaction.
	RedactMarker = "[redacted]"
	// MaxSubstitutions is the most substitutions of one redaction.
	MaxSubstitutions = 100
	// MaxSubstitutionBytes is the longest match of a substitution, in bytes.
	MaxSubstitutionBytes = 4096
	// MaxRedactLogBytes is the largest log version that a redaction reads, in
	// bytes. The service holds the log in memory.
	MaxRedactLogBytes = 64 << 20
)

// RedactLog implements Service. Each check fails closed, and the order is the
// order of what a caller may learn:
//
//  1. The reason and the substitutions, at the boundary.
//  2. The job, then job:read (a denial is ErrNotFound, as Get does), then
//     unit:redact on the unit of the job.
//  3. The log version: it must be a version of a step of this job, closed,
//     and not redacted.
//
// The service replaces each match in one pass over the old text, so the
// marker never matches a substitution. It writes the result as the next
// version, and then redacts the old version through the history model. A
// failure of the second step leaves the next version in place, and the same
// request again finishes it.
//
// A success means that each match was in the old text and that the next version
// has a marker in its place, one for matches that overlap: the service refuses a
// request with a match that is not in the old text, and a retry whose text
// differs from the text of the version that exists. The next version can hold a
// match that is part of the marker, or that a marker makes with the text next to
// it. A redaction of the marker itself keeps the text and writes a new
// version, so the service does not refuse it.
func (s *service) RedactLog(ctx context.Context, a Actor, id ID, req RedactRequest) (LogRef, error) {
	err := ctx.Err()
	if err != nil {
		return LogRef{}, fmt.Errorf("redact log: %w", err)
	}

	// Fail closed: with no artifact store the server cannot redact.
	if s.artifacts == nil {
		return LogRef{}, fmt.Errorf("%w: this server keeps no store for job logs", ErrUnsupported)
	}

	err = checkRedaction(&req)
	if err != nil {
		return LogRef{}, err
	}

	j, err := s.authorizedFor(ctx, a, id, ActionUnitRedact)
	if err != nil {
		return LogRef{}, err
	}

	old := LogVersionOf(&j, req.Version)
	if old == nil {
		return LogRef{}, fmt.Errorf("%w: job %s has no log version %s", ErrNotFound, j.ID, clip(req.Version))
	}

	// A proxy log takes no new version, so the service refuses it before it
	// reads the text. A search of the text would tell the caller whether a
	// guess is in it. Defense in depth: the store refuses the new version too.
	if isProxyLog(&j, old.ID) {
		return LogRef{}, fmt.Errorf("%w: log version %s is a proxy log, which has no later version", ErrInvalid, old.ID)
	}

	// current is false: the redaction writes the next version before it
	// redacts this one.
	err = CheckLogRedaction(old, j.State, false, history.CauseRequest)
	if err != nil {
		return LogRef{}, fmt.Errorf("redact log: %w", err)
	}

	if !old.RedactedAt.IsZero() {
		return LogRef{}, fmt.Errorf("%w: log version %s", history.ErrRedacted, old.ID)
	}

	text, err := s.readLog(ctx, &j, old)
	if err != nil {
		return LogRef{}, err
	}

	out, matches, err := substitute(ctx, text, req.Substitutions)
	if err != nil {
		return LogRef{}, s.withoutLogFacts(ctx, a, &j, err)
	}

	// Defense in depth: substitute refuses a match that is not in the text, and
	// checkRedaction refuses a request with no substitution. This check stays so
	// that a change of either cannot write a version with no change.
	if matches == 0 {
		return LogRef{}, fmt.Errorf("%w: no substitution matches log version %s", ErrInvalid, old.ID)
	}

	return s.replaceLog(ctx, &j, a, &logRedaction{old: old, text: out, matches: matches, reason: req.Reason})
}

// checkRedaction is the boundary check of a redaction: 1 to MaxSubstitutions
// substitutions with a match of 1 to MaxSubstitutionBytes bytes, and a reason
// that history.ValidateReason accepts. It refuses a value and never changes it.
func checkRedaction(req *RedactRequest) error {
	err := history.ValidateReason(req.Reason)
	if err != nil {
		return fmt.Errorf("%w: reason: %w", ErrInvalid, err)
	}

	subs := req.Substitutions
	if len(subs) == 0 || len(subs) > MaxSubstitutions {
		return fmt.Errorf("%w: send 1 to %d substitutions, not %d", ErrInvalid, MaxSubstitutions, len(subs))
	}

	for i := range subs {
		if len(subs[i].Match) == 0 || len(subs[i].Match) > MaxSubstitutionBytes {
			return fmt.Errorf("%w: the match of substitution %d must hold 1 to %d bytes", ErrInvalid, i+1,
				MaxSubstitutionBytes)
		}
	}

	return nil
}

// readLog returns the text of the log version old. It refuses a log over
// MaxRedactLogBytes.
func (s *service) readLog(ctx context.Context, j *Job, old *LogRef) ([]byte, error) {
	// Defense in depth: the size in the record and the bound of the reader below
	// both stop a log that is too large. Neither relies on the other.
	if old.Size > MaxRedactLogBytes {
		return nil, fmt.Errorf("%w: log version %s is larger than %d bytes", ErrInvalid, old.ID, MaxRedactLogBytes)
	}

	rc, err := s.artifacts.OpenLog(ctx, j.Spec.Unit.Namespace(), old.ID)
	if err != nil {
		return nil, fmt.Errorf("open log %s: %w", old.ID, err)
	}

	text, readErr := io.ReadAll(io.LimitReader(rc, MaxRedactLogBytes+1))

	err = errors.Join(readErr, rc.Close())
	if err != nil {
		return nil, fmt.Errorf("read log %s: %w", old.ID, err)
	}

	if len(text) > MaxRedactLogBytes {
		return nil, fmt.Errorf("%w: log version %s is larger than %d bytes", ErrInvalid, old.ID, MaxRedactLogBytes)
	}

	return text, nil
}

// substitute replaces each match of subs in text with RedactMarker. It looks for
// a match at each position, also inside another match, and writes one marker for
// matches that overlap, so that no part of a match stays in the text. Matches
// that only touch get one marker each: a redaction of the marker itself must
// keep the text, also where two markers touch. It returns the new text and the
// number of markers that it wrote.
// It refuses a match that is not in text: the caller must not believe that a
// secret with a wrong spelling is gone. The UnmatchedError holds the positions
// of these matches, never their text.
// It stops when ctx ends, and it refuses a new text of more than
// MaxRedactLogBytes bytes: a short match grows by the length of the marker.
func substitute(ctx context.Context, text []byte, subs []Substitution) ([]byte, int, error) {
	out := make([]byte, 0, len(text))
	matches := 0
	found := make([]bool, len(subs))
	// end is the position after the matches that the last marker replaces.
	end := 0

	for i := range text {
		// Check the context at a fixed interval, not at each byte.
		if i&0xffff == 0 {
			err := ctx.Err()
			if err != nil {
				return nil, 0, fmt.Errorf("redact log: %w", err)
			}
		}

		n := longestMatchAt(text[i:], subs, found)

		switch {
		case i < end:
			// The marker replaces this byte already. A match that starts here
			// makes the replaced part longer.
			end = max(end, i+n)
		case n > 0:
			out = append(out, RedactMarker...)
			end = i + n
			matches++
		default:
			out = append(out, text[i])
		}

		if len(out) > MaxRedactLogBytes {
			return nil, 0, fmt.Errorf("%w: the new text is larger than %d bytes", ErrInvalid, MaxRedactLogBytes)
		}
	}

	if err := checkFound(found); err != nil {
		return nil, 0, err
	}

	return out, matches, nil
}

// withoutLogFacts returns err, an error of substitute, for a caller that may
// read the log of j. Every other caller gets one fixed text for each refusal
// that depends on the text of the log: a match that is not there, with its
// position, and a new text that is too large. Such a refusal changes nothing in
// the log, so a caller with unit:redact alone could test guesses again and again
// with a request that surely fails. An authorization that fails returns its own
// error.
func (s *service) withoutLogFacts(ctx context.Context, a Actor, j *Job, err error) error {
	if !errors.Is(err, ErrInvalid) {
		return err
	}

	denied := s.authorizer.Authorize(ctx, a.Principal, ActionJobReadLogs, j.Spec.Unit)

	switch {
	case denied == nil:
		return err
	case errors.Is(denied, identity.ErrDenied):
		return fmt.Errorf(
			"%w: one or more substitutions match nothing in the log or make it too large, and the log did not change; "+
				"only a caller with %s gets the cause", ErrInvalid, ActionJobReadLogs,
		)
	default:
		return fmt.Errorf("authorize %s: %w", ActionJobReadLogs, denied)
	}
}

// checkFound returns an UnmatchedError when a match is not in the text. found has
// one entry for each substitution of the request, true when substitute saw its
// match at a position of the text.
func checkFound(found []bool) error {
	missing := 0

	var positions []int

	for k := range found {
		if found[k] {
			continue
		}

		missing++

		if missing <= maxUnmatchedPositions {
			positions = append(positions, k+1)
		}
	}

	if missing > 0 {
		return &UnmatchedError{Positions: positions, Unmatched: missing, Sent: len(found)}
	}

	return nil
}

// longestMatchAt returns the length of the longest match of subs that is a
// prefix of text, or 0. It sets found for each match that is a prefix of text.
func longestMatchAt(text []byte, subs []Substitution, found []bool) int {
	longest := 0

	for k := range subs {
		if bytes.HasPrefix(text, subs[k].Match) {
			found[k] = true
			longest = max(longest, len(subs[k].Match))
		}
	}

	return longest
}

// logRedaction is what replaceLog writes: the log version old, the new text
// that replaces it, and the number of matches.
type logRedaction struct {
	old     *LogRef
	text    []byte
	matches int
	reason  string
}

// replaceLog writes the next version of old with the new text, and then
// redacts old through the history model, with one audit entry that holds the
// number of matches and never the text.
//
// The next version can exist already: an earlier redaction of old failed after
// it wrote that version. The store then writes nothing. replaceLog redacts old
// in this case too, because the earlier request asked for it. It reports a
// success only when the version that exists holds the text of this request, by
// the hash of its record. Else it returns ErrOtherRedaction.
func (s *service) replaceLog(ctx context.Context, j *Job, a Actor, lr *logRedaction) (LogRef, error) {
	ns := j.Spec.Unit.Namespace()

	fence, err := s.fences.Fence(ctx, ns)
	if err != nil {
		return LogRef{}, fmt.Errorf("fence of %s: %w", ns, err)
	}

	next, err := s.artifacts.ReplaceLog(ctx, LogReplacement{
		Namespace: ns, Fence: fence, From: lr.old.ID, Body: bytes.NewReader(lr.text), By: a.Principal.Subject,
	})

	// The next version of old was replaced too, so it is not in the answer.
	replaced := errors.Is(err, ErrConflict)
	if err != nil && !replaced {
		return LogRef{}, fmt.Errorf("replace log %s: %w", lr.old.ID, err)
	}

	sum := sha256.Sum256(lr.text)
	done := !replaced && next.SHA256 == hex.EncodeToString(sum[:])

	r := history.Redaction{
		At: s.now().UTC(), Item: LogItem(historyUnit(j), lr.old.ID), ID: history.NewRedactionID(),
		By:     history.Actor{Subject: a.Principal.Subject, TokenID: a.Principal.TokenID, JobID: ""},
		Reason: lr.reason, Cause: history.CauseRequest, ItemKey: lr.old.ItemKey, AuditHash: "", Blobs: nil,
		KeyBlobs: nil,
		Targets:  nil,
	}

	// The entry has the number of matches only when the new version is the result
	// of this request.
	entry := s.redactEntry(j, a, lr, next.ID)
	entry.Channel = audit.ChannelFrom(ctx)

	if done {
		entry.Changes = append(
			entry.Changes,
			audit.Change{Key: "matches", Old: nil, New: strconv.Itoa(lr.matches), Layer: "", TakesEffect: ""},
		)
	}

	_, err = s.artifacts.Redact(ctx, r, nil, entry, fence)
	if errors.Is(err, history.ErrRedacted) || errors.Is(err, history.ErrLatest) {
		// Another request finished first, or no next version exists. Neither is a
		// failed second step.
		return LogRef{}, fmt.Errorf("redact log %s: %w; read the job again", lr.old.ID, err)
	}

	if err != nil {
		return LogRef{}, fmt.Errorf(
			"redact log %s: %w: a new version of the log exists, and the log version %s still holds the text; "+
				"send the same request again", lr.old.ID, err, lr.old.ID,
		)
	}

	if !done {
		return LogRef{}, fmt.Errorf(
			"%w: this request changed no text, and the log version %s is redacted now; read the log again, "+
				"choose the text from what it shows now, and send a new redaction", ErrOtherRedaction, lr.old.ID,
		)
	}

	next.Matches = lr.matches

	return next, nil
}

// historyUnit returns the history reference of the unit of j.
func historyUnit(j *Job) history.Unit {
	return history.Unit{Namespace: j.Spec.Unit.Namespace(), Tool: j.Spec.Unit.Tool(), ID: j.Spec.Unit.UnitID()}
}

// redactEntry returns the audit entry of a redaction: who, on which unit, the
// job, and the old and the new version. It never holds the text of a
// substitution. next is empty when the store did not name the new version.
func (s *service) redactEntry(j *Job, a Actor, lr *logRedaction, next string) audit.Entry {
	was := lr.old.ID

	changes := []audit.Change{
		{Key: changeKeyJob, Old: nil, New: string(j.ID), Layer: "", TakesEffect: ""},
		{Key: "log", Old: &was, New: next, Layer: "", TakesEffect: ""},
	}

	if a.Agent != "" {
		changes = append(
			changes,
			audit.Change{Key: changeKeyAgent, Old: nil, New: string(a.Agent), Layer: "", TakesEffect: ""},
		)
	}

	return s.changeEntry(j, a, ActionUnitRedact, changes, lr.reason)
}
