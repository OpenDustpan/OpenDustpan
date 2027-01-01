package runnerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// lineRequestID is a request ID in the form that the server makes.
	lineRequestID = "0123456789abcdef0123456789abcdef"
	// lineSecret is a fake token that a hostile request holds.
	lineSecret = "fake-hostile-token-4711"
	// refusedLine is the message of the line of a refusal.
	refusedLine = "runner request refused"
)

// refusalRow is one refusal with its code and the message of its log line.
type refusalRow struct {
	err   error
	code  string
	line  string
	level slog.Level
}

// refusals returns one refusal for each code of the protocol, and the refusals
// of a code that have their own error. TestEachCodeHasARefusal checks the list
// against the source of the protocol.
func refusals() []refusalRow {
	const warn, debug = slog.LevelWarn, slog.LevelDebug

	return []refusalRow{
		{runner.ErrInvalid, protocol.ErrorInvalid, refusedLine, warn},
		{errBadBody, protocol.ErrorInvalid, refusedLine, warn},
		{runner.ErrReportTooLarge, protocol.ErrorInvalid, refusedLine, warn},
		{runner.ErrBadProof, protocol.ErrorBadProof, refusedLine, debug},
		{identity.ErrUnauthenticated, protocol.ErrorBadProof, refusedLine, debug},
		{runner.ErrReplay, protocol.ErrorBadProof, refusedLine, warn},
		{runner.ErrKeyExpired, protocol.ErrorKeyExpired, refusedLine, warn},
		{runner.ErrRetired, protocol.ErrorRetired, refusedLine, warn},
		{errGrantLost, protocol.ErrorGrantLost, refusedLine, warn},
		{runner.ErrTokenUsed, protocol.ErrorTokenUsed, refusedLine, warn},
		{runner.ErrTokenExpired, protocol.ErrorTokenExpired, refusedLine, warn},
		{runner.ErrNotFound, protocol.ErrorNotFound, refusedLine, debug},
		{errSweepStoreOff, protocol.ErrorNotFound, refusedLine, warn},
		{runner.ErrClaimLost, protocol.ErrorClaimLost, refusedLine, warn},
		{job.ErrCanceled, protocol.ErrorCanceled, refusedLine, warn},
		{runner.ErrConflict, protocol.ErrorConflict, refusedLine, warn},
		{job.ErrUnstoredTooLarge, protocol.ErrorTooLarge, refusedLine, warn},
		{job.ErrUnstoredConflict, protocol.ErrorConflict, refusedLine, warn},
		{job.ErrUnstoredClosed, protocol.ErrorClaimLost, refusedLine, warn},
		{job.ErrPlanStale, protocol.ErrorPlanStale, refusedLine, warn},
		{runner.ErrVersionUnsupported, protocol.ErrorVersionUnsupported, refusedLine, warn},
		{runner.ErrVersionAhead, protocol.ErrorVersionAhead, refusedLine, warn},
		{runner.ErrLimit, protocol.ErrorRateLimited, refusedLine, warn},
		{namespace.ErrNotHome, protocol.ErrorUnavailable, "runner request failed", slog.LevelError},
		{errWrongSessionKind, protocol.ErrorWrongSessionKind, refusedLine, warn},
		{runner.ErrIsolation, protocol.ErrorIsolationRefused, refusedLine, warn},
		{proxysessionsvc.ErrRulesNotRenderable, protocol.ErrorRulesNotRenderable, refusedLine, warn},
		{proxysessionsvc.ErrNoUpstream, protocol.ErrorNoUpstream, refusedLine, warn},
		{overlapAt(""), protocol.ErrorClaimOverlap, refusedLine, warn},
		{workspace.ErrClaimReplace, protocol.ErrorClaimClosureUnproven, refusedLine, warn},
		{&workspace.TouchedBaseError{Version: "sv-1"}, protocol.ErrorClaimStaleBase, refusedLine, warn},
		{workspace.ErrClaimEmptySet, protocol.ErrorClaimEmptySet, refusedLine, warn},
		{workspace.ErrClaimBadBase, protocol.ErrorClaimBadBase, refusedLine, warn},
		{workspace.ErrClaimLocked, protocol.ErrorClaimLocked, refusedLine, warn},
		{workspace.ErrClaimEnded, protocol.ErrorClaimEnded, refusedLine, warn},
		{workspace.ErrClaimRequired, protocol.ErrorClaimRequired, refusedLine, warn},
		{errClaimJobMismatch, protocol.ErrorForbidden, refusedLine, warn},
		{errClaimTooLarge, protocol.ErrorUnprocessable, refusedLine, warn},
		{workspace.ErrClaimInvalid, protocol.ErrorUnprocessable, refusedLine, warn},
		{workspace.ErrClaimDeleted, protocol.ErrorGone, refusedLine, warn},
		{errSourceNotReady, protocol.ErrorSourceNotReady, refusedLine, debug},
		{
			fmt.Errorf("%w: %w", errProfileRefused, profile.ErrRetracted),
			protocol.ErrorProfileRefused, refusedLine, warn,
		},
		{sourceGone(errNoSnapshots), protocol.ErrorSourceFailed, refusedLine, warn},
	}
}

// overlapAt returns the refusal of a claim that overlaps another one at address.
func overlapAt(address string) error {
	var refused workspace.Claim

	return &workspace.OverlapError{Blocker: "claim-1", Address: address, Refused: refused, Case: ""}
}

// TestEachRefusalWritesOneLine checks that each refusal writes one log line with
// the request ID, also when the answer holds its whole text.
//
// Guard under test: the call of logRefused in writeRefusal.
func TestEachRefusalWritesOneLine(t *testing.T) {
	t.Parallel()

	for _, tc := range refusals() {
		t.Run(tc.code+"/"+tc.err.Error(), func(t *testing.T) {
			t.Parallel()

			rec, lines := refuse(requestid.WithContext(verifiedContext(t), lineRequestID), t, tc.err)

			var body protocol.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}

			if body.Code != tc.code {
				t.Fatalf("code = %q, want %q", body.Code, tc.code)
			}

			checkLine(t, lines, map[string]any{
				"msg": tc.line, "level": tc.level.String(), "request_id": lineRequestID, "status": float64(rec.Code),
			})
		})
	}
}

// checkLine checks that lines holds one line with the values want.
func checkLine(t *testing.T, lines []map[string]any, want map[string]any) {
	t.Helper()

	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines, want 1: %v", len(lines), lines)
	}

	for key, value := range want {
		if lines[0][key] != value {
			t.Errorf("%s = %v, want %v in %v", key, lines[0][key], value, lines[0])
		}
	}
}

// refuse returns the answer to err and the lines of its log at Debug.
func refuse(ctx context.Context, t *testing.T, err error) (*httptest.ResponseRecorder, []map[string]any) {
	t.Helper()

	var (
		h   Handler
		buf bytes.Buffer
	)

	h.logger = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	rec := httptest.NewRecorder()
	h.writeError(ctx, rec, err)

	var lines []map[string]any

	for line := range strings.Lines(buf.String()) {
		var got map[string]any
		if jerr := json.Unmarshal([]byte(line), &got); jerr != nil {
			t.Fatal(jerr)
		}

		lines = append(lines, got)
	}

	return rec, lines
}

// TestRefusalOfARestoredJobNamesItsReason checks that the line of a refusal for a job
// that a restore ended or removed has the fixed reason of the audit entry.
//
// Guard under test: lateReason in writeError.
func TestRefusalOfARestoredJobNamesItsReason(t *testing.T) {
	t.Parallel()

	for reason, cause := range map[string]error{lateRestored: job.ErrRestored, lateJobGone: errJobGone} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()

			_, lines := refuse(requestid.WithContext(verifiedContext(t), lineRequestID), t,
				fmt.Errorf("%w: %w", cause, runner.ErrClaimLost))

			checkLine(t, lines, map[string]any{
				"msg": refusedLine, "level": slog.LevelWarn.String(), "request_id": lineRequestID,
				"status": float64(http.StatusConflict), "code": protocol.ErrorClaimLost, "reason": reason,
			})
		})
	}
}

// TestEachCodeHasARefusal reads the codes from the source of the protocol, so a
// new code cannot come without a row in refusals.
func TestEachCodeHasARefusal(t *testing.T) {
	t.Parallel()

	rows := refusals()
	seen := make([]string, 0, len(rows))

	for _, tc := range rows {
		seen = append(seen, tc.code)
	}

	// The handler of the proxy records answers this code, and writeError does not.
	seen = append(seen, recordsRefusalOf(job.ErrLateRequest, 1).code)

	codes := errorCodes(t, filepath.Join("..", "..", "..", "pkg", "runner", "protocol", "protocol.go"))
	if len(codes) == 0 {
		t.Fatal("the protocol has no code: the search is broken")
	}

	for _, code := range codes {
		if !slices.Contains(seen, code) {
			t.Errorf("the code %q has no row in refusals", code)
		}
	}
}

// errorCodes returns the values of the string constants of the file path whose
// name starts with "Error".
func errorCodes(t *testing.T, path string) []string {
	t.Helper()

	var codes []string

	ast.Inspect(parseSource(t, path), func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "Error") || len(spec.Values) != 1 {
			return true
		}

		if lit, isLit := spec.Values[0].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
			code, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}

			codes = append(codes, code)
		}

		return true
	})

	return codes
}

// parseSource returns the syntax tree of the Go file path.
func parseSource(t *testing.T, path string) *ast.File {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}

	return file
}

// TestOnlyWriteRefusalRefuses checks the source: only writeRefusal gives a status
// that is no constant of a success to the answer. So a new handler cannot refuse a
// request without a log line.
func TestOnlyWriteRefusalRefuses(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	checked := 0

	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}

		for _, decl := range parseSource(t, e.Name()).Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name == "writeRefusal" || fn.Name.Name == "writeJSON" {
				continue
			}

			n := answers(fn)
			checked += n.calls

			if n.bad > 0 {
				t.Errorf("%s: %s answers %d times without writeRefusal", e.Name(), fn.Name.Name, n.bad)
			}
		}
	}

	if checked == 0 {
		t.Fatal("no function answers: the search is broken")
	}
}

// answerCount is the number of calls of a function that write a status, and the
// number of these calls whose status is not one of the constants of a success.
type answerCount struct{ calls, bad int }

// answers counts the calls in fn that write a status.
func answers(fn *ast.FuncDecl) answerCount {
	var n answerCount

	ast.Inspect(fn, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}

		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !slices.Contains([]string{"WriteHeader", "writeJSON", "Error", "NotFound"}, sel.Sel.Name) {
			return true
		}

		if sel.Sel.Name == "Error" || sel.Sel.Name == "NotFound" {
			if pkg, isName := sel.X.(*ast.Ident); isName && pkg.Name == "http" {
				n.bad++
			}

			return true
		}

		n.calls++

		if !slices.ContainsFunc(call.Args, isSuccess) {
			n.bad++
		}

		return true
	})

	return n
}

// isSuccess reports whether e is the constant of a status of success.
func isSuccess(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)

	return ok && slices.Contains([]string{"StatusOK", "StatusCreated", "StatusNoContent"}, sel.Sel.Name)
}

// TestTheRefusedLineQuotesNoRequest sends hostile text to each layer of the line,
// as if the other layers failed.
func TestTheRefusedLineQuotesNoRequest(t *testing.T) {
	t.Parallel()

	quoted := fmt.Errorf("%w: unknown name %q", runner.ErrInvalid, lineSecret)

	for name, tc := range map[string]struct {
		id  string
		err error
	}{
		// Guard under test: quotedText in refusalText.
		"quoted value": {lineRequestID, quoted},
		// Guard under test: the last part of quotedText.
		"value with no end": {lineRequestID, fmt.Errorf("%w: name \"%s", runner.ErrInvalid, lineSecret)},
		// Guard under test: the overlap in refusalText.
		"address of an overlap": {lineRequestID, fmt.Errorf("register: %w", overlapAt(lineSecret))},
		// Guard under test: the Debug rule of logRefused.
		"failed proof": {lineRequestID, fmt.Errorf("proof of %s: %w", lineSecret, runner.ErrBadProof)},
		// Guard under test: safeRequestID.
		"request ID": {lineSecret, runner.ErrRetired},
		// Guard under test: the answer holds this text, so the line has the code only.
		"text of the answer": {lineRequestID, fmt.Errorf("%w: %s", workspace.ErrClaimInvalid, lineSecret)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, lines := refuse(requestid.WithContext(verifiedContext(t), tc.id), t, tc.err)
			if len(lines) != 1 {
				t.Fatalf("the log holds %d lines, want 1", len(lines))
			}

			if got := fmt.Sprint(lines[0]); strings.Contains(got, lineSecret) {
				t.Errorf("the line %s holds the text of the request", got)
			}
		})
	}
}

// TestDecodeBodyNamesNoMember checks that the error of a body names the place of
// the fault and no text of the body.
//
// Guard under test: bodyFault, which does not wrap the error of the decoder.
func TestDecodeBodyNamesNoMember(t *testing.T) {
	t.Parallel()

	unknown := `"` + lineSecret + `":`

	for name, tc := range map[string]struct{ body, want string }{
		"duplicate member":         {`{"message":"a","message":"` + lineSecret + `"}`, "at byte "},
		"duplicate unknown member": {`{` + unknown + `1,` + unknown + `2}`, "at byte "},
		"wrong type":               {`{"succeeded":"` + lineSecret + `"}`, "at byte "},
		"broken JSON":              {`{"message":"` + lineSecret + `" x`, "at byte "},
		"broken value":             {`{` + unknown + `{"a" x}}`, "at byte "},
		"text":                     {lineSecret, "at byte "},
		"other letter case":        {`{"MESSAGE":"` + lineSecret + `"}`, "another letter case than message"},
		"much unknown content":     {`{` + unknown + `"` + strings.Repeat("a", maxIgnoredBytes) + `"}`, "bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var req protocol.Finish

			_, err := decodeBody([]byte(tc.body), &req)
			if !errors.Is(err, errBadBody) {
				t.Fatalf("decodeBody = %v, want errBadBody", err)
			}

			if strings.Contains(err.Error(), lineSecret) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the error is %q, want %q and no text of the body", err, tc.want)
			}
		})
	}
}

// TestBodyFaultHidesAnUnknownError checks an error of a kind that bodyFault does not
// know: its text can hold a part of the body.
//
// Guard under test: the last return of bodyFault.
func TestBodyFaultHidesAnUnknownError(t *testing.T) {
	t.Parallel()

	if err := bodyFault(fmt.Errorf("read %s: %w", lineSecret, os.ErrInvalid)); err.Error() != errBadBody.Error() {
		t.Errorf("bodyFault = %q, want %q", err, errBadBody)
	}
}

// TestClientReleaseNamesNoText checks that the error of a release holds no free
// text of the client.
//
// Guard under test: clientRelease, which does not wrap the error of ParseRelease and
// removes the pre-release tag before CheckSkew.
func TestClientReleaseNamesNoText(t *testing.T) {
	t.Parallel()

	var h Handler

	h.release = runner.Release{Major: 1, Minor: 2, Patch: 3, Pre: ""}

	for _, raw := range []string{lineSecret, "99.0.0-" + lineSecret, "1.2." + lineSecret} {
		_, err := h.clientRelease("release header", raw)
		if err == nil {
			t.Errorf("clientRelease(%q) worked", raw)

			continue
		}

		if strings.Contains(err.Error(), lineSecret) {
			t.Errorf("the error %q holds the text of the client", err)
		}
	}
}

// TestALogRefusalWritesOneLine checks the refusals of a log chunk, whose answer
// does not come from writeError.
//
// Guard under test: writeRefusal in refuseLog.
func TestALogRefusalWritesOneLine(t *testing.T) {
	t.Parallel()

	var (
		h   Handler
		buf bytes.Buffer
	)

	h.logger = slog.New(slog.NewTextHandler(&buf, nil))

	refused := invalidLog(logRefusedOutOfOrder, "plan", "chunk 7 is not the next one")
	h.writeRefusal(requestid.WithContext(verifiedContext(t), lineRequestID), httptest.NewRecorder(), refusedRequest{
		err: refused, status: refused.status, body: refused.body, reason: refused.reason,
	})

	for _, want := range []string{
		refusedLine, "status=" + strconv.Itoa(http.StatusBadRequest), "reason=" + logRefusedOutOfOrder,
		"request_id=" + lineRequestID,
	} {
		if strings.Count(buf.String(), want) != 1 {
			t.Errorf("the log %q holds %q %d times, want 1", buf.String(), want, strings.Count(buf.String(), want))
		}
	}
}
