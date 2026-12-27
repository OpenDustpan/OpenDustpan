package job_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// svcArtifacts is a job.ArtifactStore over one log text. It records the calls
// in order.
type svcArtifacts struct {
	text string
	// split is the position in text where the first read of the log ends.
	split     int
	openErr   error
	replace   error
	redactErr error
	// conflictOnRetry makes ReplaceLog answer ErrConflict from the second call,
	// as the contract says for a version that is no longer the current one.
	conflictOnRetry bool
	// made is the version that the first ReplaceLog wrote. A later call returns
	// it and writes nothing, as the contract says for a version that is already
	// replaced.
	made         *job.LogRef
	replaceCalls int
	// openHook runs when OpenLog is called.
	openHook func()

	calls    []string
	replaced []byte
	redacted []history.Redaction
	entries  []audit.Entry
	by       string
}

func newSvcArtifacts(text string) *svcArtifacts {
	return &svcArtifacts{
		text: text, split: 0, openErr: nil, replace: nil, redactErr: nil, conflictOnRetry: false, made: nil,
		replaceCalls: 0, openHook: nil, calls: nil, replaced: nil, redacted: nil, entries: nil, by: "",
	}
}

func (*svcArtifacts) OpenPlanPart(context.Context, namespace.Name, string, job.OutputKind) (io.ReadCloser, error) {
	return nil, job.ErrNotFound
}

func (a *svcArtifacts) OpenLog(_ context.Context, _ namespace.Name, version string) (io.ReadCloser, error) {
	a.calls = append(a.calls, "open "+version)

	if a.openHook != nil {
		a.openHook()
	}

	if a.openErr != nil {
		return nil, a.openErr
	}

	first := strings.NewReader(a.text[:a.split])
	rest := strings.NewReader(a.text[a.split:])

	return io.NopCloser(io.MultiReader(first, rest)), nil
}

func (a *svcArtifacts) ReplaceLog(_ context.Context, r job.LogReplacement) (job.LogRef, error) {
	a.calls = append(a.calls, "replace "+r.From)
	a.replaceCalls++

	if a.conflictOnRetry && a.replaceCalls > 1 {
		return job.LogRef{}, job.ErrConflict
	}

	if a.replace != nil {
		return job.LogRef{}, a.replace
	}

	if a.made != nil {
		return *a.made, nil
	}

	text, err := io.ReadAll(r.Body)
	if err != nil {
		return job.LogRef{}, fmt.Errorf("read body: %w", err)
	}

	a.replaced, a.by = text, r.By
	sum := sha256.Sum256(text)

	a.made = &job.LogRef{
		ID: "jlv-2", ItemKey: "", Version: 2, Chunks: 1, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(text)),
		CreatedAt: time.Time{}, ClosedAt: time.Time{}, ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		ReplacedBy: r.By, Matches: 0,
		Replaces: "",
	}

	return *a.made, nil
}

func (a *svcArtifacts) Redact(
	_ context.Context, r history.Redaction, _ []string, e audit.Entry, _ namespace.Fence,
) (history.Redaction, error) {
	a.calls = append(a.calls, "redact "+r.Item.Item)

	if a.redactErr != nil {
		return history.Redaction{}, a.redactErr
	}

	a.redacted = append(a.redacted, r)
	a.entries = append(a.entries, e)

	return r, nil
}

const redactLogID = "jlv-1"

// redactRig returns a rig whose authorizer lets every subject read the job and
// redact on the unit, over the store of logs arts.
func redactRig(t *testing.T, arts *svcArtifacts, opts ...rigOption) *rig {
	t.Helper()

	opts = append([]rigOption{func(cfg *job.ServiceConfig, r *rig) {
		cfg.Artifacts = arts

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionUnitRedact, job.ActionJobReadLogs} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	}}, opts...)

	return newRig(t, opts...)
}

// seedLog stores a job whose plan step holds the closed log version jlv-1.
func (r *rig) seedLog(mod func(*job.LogRef)) {
	closed := r.now.Add(-time.Hour)
	ref := job.LogRef{
		ID: redactLogID, ItemKey: "itk-1", Version: 1, Chunks: 1, SHA256: "", Size: 20,
		CreatedAt: closed.Add(-time.Minute), ClosedAt: closed, ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0,
		Replaces: "",
	}

	if mod != nil {
		mod(&ref)
	}

	r.seed(func(j *job.Job) {
		j.Phases[0].Steps = []job.StepRecord{{
			Name: "plan", Token: 1, ExitCode: 0, StartedAt: closed.Add(-time.Minute), FinishedAt: closed, Log: &ref,
			Earlier:     nil,
			CleanupMode: "",
			RunAs:       nil,
		}}
	})
}

func subsOf(matches ...string) []job.Substitution {
	subs := make([]job.Substitution, 0, len(matches))
	for _, m := range matches {
		subs = append(subs, job.Substitution{Match: []byte(m)})
	}

	return subs
}

func redactReq(reason string, subs ...string) job.RedactRequest {
	return job.RedactRequest{Version: redactLogID, Substitutions: subsOf(subs...), Reason: reason}
}

func TestServiceActionsRedactReplacesEachMatch(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts("token=hunter2 and s3cr3t; hunter2")
	r := redactRig(t, arts)
	r.seedLog(nil)

	got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID,
		redactReq("a token in the log", "hunter2", "s3cr3t"))
	if err != nil {
		t.Fatalf("RedactLog = %v", err)
	}

	if want := "token=[redacted] and [redacted]; [redacted]"; string(arts.replaced) != want {
		t.Errorf("new text = %q, want %q", arts.replaced, want)
	}

	if got.ID != "jlv-2" || got.Matches != 3 || arts.by != "carol" {
		t.Errorf("answer = %+v by %q, want jlv-2 with 3 matches by carol", got, arts.by)
	}

	// The new version is written first, then the old one is redacted.
	if want := "open jlv-1,replace jlv-1,redact jlv-1"; strings.Join(arts.calls, ",") != want {
		t.Errorf("calls = %v, want %s", arts.calls, want)
	}

	checkRedaction(t, r, arts)
	checkRedactionEntry(t, arts)
}

func checkRedaction(t *testing.T, r *rig, arts *svcArtifacts) {
	t.Helper()

	if len(arts.redacted) != 1 {
		t.Fatalf("redactions = %d, want 1", len(arts.redacted))
	}

	red := arts.redacted[0]
	if red.Cause != history.CauseRequest || red.Reason != "a token in the log" || red.ItemKey != "itk-1" ||
		red.By.Subject != "carol" || red.ID == "" {
		t.Errorf("redaction = %+v, want a request redaction by carol with the item key", red)
	}

	item := red.Item
	if item.Item != redactLogID || item.Kind != secret.ItemKindJobLog || item.Unit.ID != "unt-web" ||
		item.Unit.Namespace != r.unit.Namespace() {
		t.Errorf("item = %+v, want the log version jlv-1 of the unit", item)
	}
}

func checkRedactionEntry(t *testing.T, arts *svcArtifacts) {
	t.Helper()

	e := arts.entries[0]
	if e.Action != string(job.ActionUnitRedact) || e.Subject != "carol" || e.Outcome != audit.OutcomeSuccess ||
		e.Reason != "a token in the log" {
		t.Errorf("entry = %+v, want unit:redact by carol with the reason", e)
	}

	// The audit entry holds the number of matches and never the text.
	if text := fmt.Sprintf("%+v", e); strings.Contains(text, "hunter2") || strings.Contains(text, "s3cr3t") {
		t.Errorf("entry holds the text of a substitution: %s", text)
	}
}

// TestServiceActionsRedactReplacesInOnePass proves that the marker is never
// matched by a later substitution.
func TestServiceActionsRedactReplacesInOnePass(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts("x redacted [red")
	r := redactRig(t, arts)
	r.seedLog(nil)

	got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "x", "redacted", "[red"))
	if err != nil {
		t.Fatalf("RedactLog = %v", err)
	}

	if want := "[redacted] [redacted] [redacted]"; string(arts.replaced) != want || got.Matches != 3 {
		t.Errorf("new text = %q with %d matches, want %q with 3", arts.replaced, got.Matches, want)
	}
}

// TestServiceActionsRedactOfTheMarkerKeepsTheText proves the way out for a log
// version with a wrong record: a redaction of the marker makes a new version
// with the same text.
func TestServiceActionsRedactOfTheMarkerKeepsTheText(t *testing.T) {
	t.Parallel()

	const text = "token=[redacted] and [redacted]\n"

	arts := newSvcArtifacts(text)
	r := redactRig(t, arts)
	r.seedLog(nil)

	got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("repair", job.RedactMarker))
	if err != nil {
		t.Fatalf("RedactLog = %v", err)
	}

	if string(arts.replaced) != text || got.Matches != 2 {
		t.Errorf("new text = %q with %d matches, want %q with 2", arts.replaced, got.Matches, text)
	}
}

// TestServiceActionsRedactTakesTheLongestMatch checks that, at each position,
// the longest match wins, so that no tail of a longer secret stays in the log.
func TestServiceActionsRedactTakesTheLongestMatch(t *testing.T) {
	t.Parallel()

	for _, order := range [][]string{{"SECRET", "SECRETTAIL99"}, {"SECRETTAIL99", "SECRET"}} {
		arts := newSvcArtifacts("key=SECRETTAIL99 end")
		r := redactRig(t, arts)
		r.seedLog(nil)

		got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", order...))
		if err != nil {
			t.Fatalf("RedactLog(%v) = %v", order, err)
		}

		if want := "key=[redacted] end"; string(arts.replaced) != want || got.Matches != 1 {
			t.Errorf("order %v: new text = %q with %d matches, want %q with 1", order, arts.replaced, got.Matches, want)
		}
	}
}

// TestServiceActionsRedactRefusesAnOutputThatIsTooLarge checks that the new
// text is bounded: each one-byte match grows by the length of the marker.
func TestServiceActionsRedactRefusesAnOutputThatIsTooLarge(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts(strings.Repeat("x", job.MaxRedactLogBytes/len(job.RedactMarker)+1))
	r := redactRig(t, arts)
	r.seedLog(nil)

	_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "x"))
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("RedactLog = %v, want ErrInvalid", err)
	}

	if len(arts.replaced) != 0 || len(arts.redacted) != 0 {
		t.Errorf("replaced %d bytes and redacted %v, want no write", len(arts.replaced), arts.redacted)
	}
}

// TestServiceActionsRedactStopsOnACanceledContext checks that the substitution
// loop reads the context, so a canceled request writes nothing.
func TestServiceActionsRedactStopsOnACanceledContext(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts(strings.Repeat("x", 1<<20))
	r := redactRig(t, arts)
	r.seedLog(nil)

	ctx, cancel := context.WithCancel(t.Context())
	arts.openHook = cancel

	_, err := r.svc.RedactLog(ctx, actorOf("carol"), approveID, redactReq("why", "x"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RedactLog = %v, want context.Canceled", err)
	}

	if len(arts.replaced) != 0 || len(arts.redacted) != 0 {
		t.Errorf("replaced %d bytes and redacted %v, want no write", len(arts.replaced), arts.redacted)
	}
}

// TestServiceActionsRedactRefusesAMatchThatIsNotThere checks that a request
// with a match that the log does not hold writes nothing and names the position
// of each such match, never its text.
func TestServiceActionsRedactRefusesAMatchThatIsNotThere(t *testing.T) {
	t.Parallel()

	const hit, miss = "hunter2", "s3cr3t"

	many := append([]string{hit}, slices.Repeat([]string{miss}, 13)...)
	cases := []struct {
		name    string
		matches []string
		want    string
	}{
		{name: "one", matches: []string{hit, miss}, want: "substitution 2 of 2 matches nothing"},
		{name: "two", matches: []string{miss, hit, miss}, want: "substitutions 1, 3 of 3 match nothing"},
		{
			name:    "more than the list",
			matches: many,
			want:    "substitutions 2, 3, 4, 5, 6, 7, 8, 9, 10, 11 and 3 more of 14",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arts := newSvcArtifacts("token=hunter2")
			r := redactRig(t, arts)
			r.seedLog(nil)

			_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", tc.matches...))
			if !errors.Is(err, job.ErrInvalid) || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), miss) {
				t.Errorf("RedactLog = %v, want ErrInvalid with %q and no text of a match", err, tc.want)
			}

			if arts.replaced != nil || len(arts.redacted) != 0 {
				t.Errorf("replaced %q and redacted %v, want no write", arts.replaced, arts.redacted)
			}
		})
	}
}

// TestServiceActionsRedactTellsNoGuessToACallerThatMayNotReadTheLog checks that
// a caller with unit:redact and no job:read-logs gets the same refusal for a
// guess that is in the log and for one that is not, next to a text that is
// surely not in it. In a large log, a short guess that is there also makes the
// new text too large. No refusal writes a version.
func TestServiceActionsRedactTellsNoGuessToACallerThatMayNotReadTheLog(t *testing.T) {
	t.Parallel()

	const absent = "not in the log"

	for name, tc := range map[string]struct{ log, right, wrong string }{
		"a match that is not there": {log: "token=hunter2", right: "hunter2", wrong: "hunter3"},
		"a new text that is too large": {
			log:   strings.Repeat("x", job.MaxRedactLogBytes/len(job.RedactMarker)+1),
			right: "x", wrong: "y",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			right := refuseUnread(t, tc.log, nil, tc.right, absent)
			wrong := refuseUnread(t, tc.log, nil, tc.wrong, absent)

			if !errors.Is(right, job.ErrInvalid) || right.Error() != wrong.Error() {
				t.Errorf("a right guess = %q, a wrong guess = %q, want one ErrInvalid for both", right, wrong)
			}

			if err := refuseUnread(t, tc.log, errNoRights, tc.right, absent); !errors.Is(err, errNoRights) {
				t.Errorf("RedactLog with a failed authorization = %v, want its error", err)
			}
		})
	}
}

// refuseUnread sends a redaction of a log with the text log for a caller with no
// job:read-logs, and returns the refusal. fail is the error of that
// authorization, nil for a denial.
func refuseUnread(t *testing.T, log string, fail error, matches ...string) error {
	t.Helper()

	arts := newSvcArtifacts(log)
	r := redactRig(t, arts)
	r.seedLog(nil)

	key := string(job.ActionJobReadLogs) + " " + r.unit.String()
	delete(r.authz.allow, key)
	r.authz.fail[key] = fail

	_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", matches...))
	if err == nil || arts.replaced != nil || len(arts.redacted) != 0 {
		t.Fatalf("RedactLog = %v, replaced %d bytes and redacted %v, want a refusal and no write",
			err, len(arts.replaced), arts.redacted)
	}

	if _, ok := errors.AsType[*job.UnmatchedError](err); ok {
		t.Errorf("RedactLog = %v, want no positions and no counts", err)
	}

	return err
}

// TestServiceActionsRedactCountsAMatchInsideALongerOne checks that a match that
// the log holds only inside a longer match is no refusal.
func TestServiceActionsRedactCountsAMatchInsideALongerOne(t *testing.T) {
	t.Parallel()

	r := redactRig(t, newSvcArtifacts("token=hunter2"))
	r.seedLog(nil)

	got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2", "nter"))
	if err != nil || got.Matches != 1 {
		t.Errorf("RedactLog = %+v, %v, want one match", got, err)
	}
}

// TestServiceActionsRedactOverlapAtEachSplit checks that no part of matches that
// overlap stays, at each position where one read of the log can end.
func TestServiceActionsRedactOverlapAtEachSplit(t *testing.T) {
	t.Parallel()

	const text = "k=abcdefgh;"

	for split := range len(text) + 1 {
		arts := newSvcArtifacts(text)
		arts.split = split
		r := redactRig(t, arts)
		r.seedLog(nil)

		got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "abc", "cdef", "fgh"))
		if err != nil || got.Matches != 1 || string(arts.replaced) != "k=[redacted];" {
			t.Errorf(
				"split at %d: RedactLog = %+v, %v with the text %q, want one marker",
				split,
				got,
				err,
				arts.replaced,
			)
		}
	}
}

// TestServiceActionsRedactRetry checks the request after a redaction whose
// second step failed. A request that makes the same text finishes the first
// one. A request that makes another text is refused, because the version that
// exists does not hold what it asks for. Each of them shreds the old version.
func TestServiceActionsRedactRetry(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		reason  string
		subs    []string
		matches int
		refused bool
	}{
		{name: "the same request", reason: "why", subs: []string{"hunter2", "s3cr3t"}, matches: 3, refused: false},
		{name: "another reason", reason: "other", subs: []string{"s3cr3t", "hunter2"}, matches: 3, refused: false},
		{name: "more matches", reason: "why", subs: []string{"hunter2", "s3cr3t", "key9"}, matches: 0, refused: true},
		{name: "fewer matches", reason: "why", subs: []string{"hunter2"}, matches: 0, refused: true},
		{name: "other matches", reason: "why", subs: []string{"key9"}, matches: 0, refused: true},
		{name: "a longer match", reason: "why", subs: []string{"hunter2 key9", "s3cr3t"}, matches: 0, refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arts := newSvcArtifacts("a=hunter2 b=s3cr3t c=hunter2 key9")
			r := failedRedaction(t, arts)

			got, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq(tc.reason, tc.subs...))

			if !tc.refused && (err != nil || got.ID != "jlv-2" || got.Matches != tc.matches) {
				t.Errorf("answer = %+v, %v, want jlv-2 with %d matches", got, err, tc.matches)
			}

			if tc.refused &&
				(!errors.Is(err, job.ErrOtherRedaction) || !strings.Contains(err.Error(), "new redaction")) {
				t.Errorf("answer = %+v, %v, want ErrOtherRedaction that asks for a new redaction", got, err)
			}

			if len(arts.redacted) != 1 || arts.redacted[0].Item.Item != redactLogID {
				t.Fatalf("redacted = %+v, want the old version once", arts.redacted)
			}

			checkRetryEntry(t, &arts.entries[0], tc.reason, tc.matches)
		})
	}
}

// failedRedaction returns a rig with a redaction that wrote the version jlv-2
// and then failed to redact the version jlv-1.
func failedRedaction(t *testing.T, arts *svcArtifacts) *rig {
	t.Helper()

	arts.redactErr = errRedactFault

	r := redactRig(t, arts)
	r.seedLog(nil)

	_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2", "s3cr3t"))
	if !errors.Is(err, errRedactFault) || !strings.Contains(err.Error(), "still holds the text") {
		t.Fatalf("first RedactLog = %v, want the fault and that the old version holds the text", err)
	}

	if !strings.Contains(err.Error(), "send the same request again") {
		t.Errorf("first RedactLog = %v, want what to do", err)
	}

	arts.redactErr = nil

	return r
}

var errRedactFault = errors.New("injected redaction fault")

// checkRetryEntry checks the audit entry of the old version. It holds the
// number of matches only when the new version is the result of the request.
// matches is 0 for an entry that must not hold a number.
func checkRetryEntry(t *testing.T, e *audit.Entry, reason string, matches int) {
	t.Helper()

	want, got := []string{}, []string{}
	if matches > 0 {
		want = append(want, strconv.Itoa(matches))
	}

	for i := range e.Changes {
		if e.Changes[i].Key == "matches" {
			got = append(got, e.Changes[i].New)
		}
	}

	if e.Reason != reason || !slices.Equal(got, want) {
		t.Errorf("entry = %+v, want the reason %q and the number of matches %v", e, reason, want)
	}
}

// TestServiceActionsRedactAfterALaterVersion checks a redaction whose second
// step failed and whose new version was replaced after it. The old version
// must not stay readable, and the answer is not a success.
func TestServiceActionsRedactAfterALaterVersion(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts("a=hunter2 b=s3cr3t")
	arts.conflictOnRetry = true
	r := failedRedaction(t, arts)

	_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2", "s3cr3t"))
	if !errors.Is(err, job.ErrOtherRedaction) || !strings.Contains(err.Error(), "new redaction") {
		t.Fatalf("retry = %v, want ErrOtherRedaction that asks for a new redaction", err)
	}

	if len(arts.redacted) != 1 || arts.redacted[0].Item.Item != redactLogID {
		t.Errorf("redacted = %+v, want the old version once", arts.redacted)
	}
}

// TestServiceActionsRedactRetryFault checks that a retry whose second step
// fails again never says that the old version is redacted.
func TestServiceActionsRedactRetryFault(t *testing.T) {
	t.Parallel()

	arts := newSvcArtifacts("a=hunter2 b=s3cr3t")
	r := failedRedaction(t, arts)
	arts.redactErr = errRedactFault

	_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2"))
	if !errors.Is(err, errRedactFault) || !strings.Contains(err.Error(), "still holds the text") {
		t.Errorf("retry = %v, want the fault and that the old version holds the text", err)
	}
}

// TestServiceActionsRedactRace checks a second step that finds another state
// than the first step left: another request redacted the version, or no next
// version exists. The error must not say that the version still holds the text.
func TestServiceActionsRedactRace(t *testing.T) {
	t.Parallel()

	for _, want := range []error{history.ErrRedacted, history.ErrLatest} {
		arts := newSvcArtifacts("a=hunter2")
		arts.redactErr = want
		r := redactRig(t, arts)
		r.seedLog(nil)

		_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2"))
		if !errors.Is(err, want) || strings.Contains(err.Error(), "still holds the text") {
			t.Errorf("RedactLog = %v, want %v and no word about the old text", err, want)
		}
	}
}

// redactCase is one request that RedactLog must refuse before it writes a
// version or a redaction.
type redactCase struct {
	name string
	mod  func(*job.LogRef)
	prep func(*rig, *svcArtifacts)
	id   job.ID
	req  job.RedactRequest
	want error
}

// redactRefuses returns a case of a redaction by carol of the log version
// jlv-1 that fails with want. The options change the request.
func redactRefuses(name string, want error, opts ...func(*redactCase)) redactCase {
	c := redactCase{
		name: name, mod: nil, prep: nil, id: approveID, req: redactReq("a token in the log", "hunter2"), want: want,
	}

	for _, o := range opts {
		o(&c)
	}

	return c
}

func rMod(f func(*job.LogRef)) func(*redactCase) { return func(c *redactCase) { c.mod = f } }

func rPrep(f func(*rig, *svcArtifacts)) func(*redactCase) { return func(c *redactCase) { c.prep = f } }

func rID(id job.ID) func(*redactCase) { return func(c *redactCase) { c.id = id } }

func rReq(f func(*job.RedactRequest)) func(*redactCase) { return func(c *redactCase) { f(&c.req) } }

// redactRefusals are the hostile requests, each against one layer alone.
func redactRefusals() []redactCase {
	key := func(r *rig, action identity.Action) string { return string(action) + " " + r.unit.String() }
	// Each hostile value below would match the text of the log, so only its own
	// guard refuses it.
	tooMany := make([]string, 0, job.MaxSubstitutions+1)
	for i := range job.MaxSubstitutions + 1 {
		tooMany = append(tooMany, fmt.Sprintf("hunter%d", i))
	}

	tooLong := "hunter2" + strings.Repeat("a", job.MaxSubstitutionBytes)
	// tooLong is one byte over the bound of a match; the text of a case holds it.

	return []redactCase{
		redactRefuses("unknown job", job.ErrNotFound, rID("job-missing")),
		// The store holds the job under the ID, so only the prefix check refuses it.
		redactRefuses("id with no job prefix", job.ErrNotFound, rID("x-1"),
			rPrep(func(r *rig, _ *svcArtifacts) {
				j := r.store.jobs[approveID]
				j.ID = "x-1"
				r.store.jobs["x-1"] = j
			})),
		redactRefuses("no read action", job.ErrNotFound,
			rPrep(func(r *rig, _ *svcArtifacts) { delete(r.authz.allow, key(r, job.ActionJobRead)) })),
		redactRefuses("read but no redact action", identity.ErrDenied,
			rPrep(func(r *rig, _ *svcArtifacts) { delete(r.authz.allow, key(r, job.ActionUnitRedact)) })),
		redactRefuses("the authorizer fails on redact", identity.ErrDenied,
			rPrep(func(r *rig, _ *svcArtifacts) { r.authz.fail[key(r, job.ActionUnitRedact)] = errNoRights })),
		redactRefuses("version of no step of the job", job.ErrNotFound,
			rReq(func(q *job.RedactRequest) { q.Version = "jlv-9" })),
		redactRefuses("empty version", job.ErrNotFound, rReq(func(q *job.RedactRequest) { q.Version = "" })),
		redactRefuses("log that is open", history.ErrInProgress,
			rMod(func(l *job.LogRef) { l.ClosedAt = time.Time{} })),
		redactRefuses("log that is redacted", history.ErrRedacted,
			rMod(func(l *job.LogRef) { l.RedactedAt = l.CreatedAt })),
		redactRefuses("log that is too large", job.ErrInvalid,
			rMod(func(l *job.LogRef) { l.Size = job.MaxRedactLogBytes + 1 })),
		redactRefuses("text that is too large", job.ErrInvalid,
			// The record says 20 bytes, the reader gives more. A match of the first
			// bytes keeps the new text under the bound, so only the check after the
			// read refuses.
			rPrep(func(_ *rig, a *svcArtifacts) {
				a.text = tooLong + strings.Repeat("a", job.MaxRedactLogBytes-len(tooLong)+1)
			}),
			rReq(func(q *job.RedactRequest) { q.Substitutions = subsOf(tooLong[:job.MaxSubstitutionBytes]) })),
		redactRefuses("the log cannot be opened", errDriver,
			rPrep(func(_ *rig, a *svcArtifacts) { a.openErr = errDriver })),
		redactRefuses("the log is shredded", secret.ErrShredded,
			rPrep(func(_ *rig, a *svcArtifacts) { a.openErr = secret.ErrShredded })),
		redactRefuses("no substitution matches", job.ErrInvalid,
			rReq(func(q *job.RedactRequest) { q.Substitutions = subsOf("absent") })),
		redactRefuses("no substitution", job.ErrInvalid,
			rReq(func(q *job.RedactRequest) { q.Substitutions = []job.Substitution{} })),
		redactRefuses("empty match", job.ErrInvalid,
			rReq(func(q *job.RedactRequest) { q.Substitutions = subsOf("a", "") })),
		redactRefuses("too many substitutions", job.ErrInvalid,
			rReq(func(q *job.RedactRequest) { q.Substitutions = subsOf(tooMany...) })),
		redactRefuses("match too long", job.ErrInvalid,
			rPrep(func(_ *rig, a *svcArtifacts) { a.text = "token=" + tooLong }),
			rReq(func(q *job.RedactRequest) { q.Substitutions = subsOf(tooLong) })),
		redactRefuses("empty reason", job.ErrInvalid, rReq(func(q *job.RedactRequest) { q.Reason = "" })),
		redactRefuses("hidden character in the reason", job.ErrInvalid,
			rReq(func(q *job.RedactRequest) { q.Reason = "r" + bidiOverride() })),
	}
}

// TestServiceActionsRedactRefuses holds the hostile cases: each guard of
// RedactLog refuses before it writes a version or a redaction.
func TestServiceActionsRedactRefuses(t *testing.T) {
	t.Parallel()

	for _, tc := range redactRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arts := newSvcArtifacts("token=hunter2")
			r := redactRig(t, arts)
			r.seedLog(tc.mod)

			if tc.prep != nil {
				tc.prep(r, arts)
			}

			_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), tc.id, tc.req)
			if !errors.Is(err, tc.want) {
				t.Fatalf("RedactLog = %v, want %v", err, tc.want)
			}

			for _, c := range arts.calls {
				if strings.HasPrefix(c, "replace") || strings.HasPrefix(c, "redact") {
					t.Errorf("a refused redaction made the call %q", c)
				}
			}
		})
	}
}

func TestServiceActionsRedactStopsOnAStoreFault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		arts       func(*svcArtifacts)
		fence      bool
		want       error
		wantRedact bool
	}{
		{"replace fails", func(a *svcArtifacts) { a.replace = errDriver }, false, errDriver, false},
		{"redact fails", func(a *svcArtifacts) { a.redactErr = history.ErrLatest }, false, history.ErrLatest, true},
		{"fence fails", func(*svcArtifacts) {}, true, errDriver, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arts := newSvcArtifacts("token=hunter2")
			tc.arts(arts)

			r := redactRig(t, arts, func(cfg *job.ServiceConfig, _ *rig) {
				if tc.fence {
					cfg.Fences = svcFences{err: errDriver}
				}
			})
			r.seedLog(nil)

			_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), approveID, redactReq("why", "hunter2"))
			if !errors.Is(err, tc.want) {
				t.Fatalf("RedactLog = %v, want %v", err, tc.want)
			}

			if redacted := strings.Contains(strings.Join(arts.calls, ","), "redact"); redacted != tc.wantRedact {
				t.Errorf("calls = %v, want a redact call: %t", arts.calls, tc.wantRedact)
			}
		})
	}
}
