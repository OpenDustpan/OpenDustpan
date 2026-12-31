package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// olderStateWorkspaces serves the sensitive stub, and also an older state
// version sv-second123 with the same outputs. The current version stays
// sv-test123.
type olderStateWorkspaces struct {
	sensitiveOutputsWorkspaces
}

func (o olderStateWorkspaces) ReadState(
	ctx context.Context, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	if id.String() != "sv-second123" {
		return o.sensitiveOutputsWorkspaces.ReadState(ctx, id)
	}

	sv := sensitiveStateVersion()
	sv.ID = id

	return sv, nil
}

// newOutputHandler returns a production Handler over the sensitive-output
// stub with authz as the authorizer and the states port of the test.
func newOutputHandler(t *testing.T, authz identity.Authorizer, checker outputshare.Checker) *tfe.Handler {
	t.Helper()

	return outputHandlerWithAuth(t, authz, checker, tokenAuthenticator{})
}

func outputHandlerWithAuth(
	t *testing.T,
	authz identity.Authorizer,
	checker outputshare.Checker,
	auth identity.Authenticator,
) *tfe.Handler {
	t.Helper()
	return outputHandlerWithAudit(t, authz, checker, auth, newTestAudit())
}

func outputHandlerWithAudit(
	t *testing.T,
	authz identity.Authorizer,
	checker outputshare.Checker,
	auth identity.Authenticator,
	entries *testAudit,
) *tfe.Handler {
	t.Helper()
	ws := olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}}
	return outputHandlerOver(t, outputPorts{authz: authz, checker: checker, auth: auth, ws: ws, entries: entries})
}

// outputPorts are the ports of an output handler of the tests.
type outputPorts struct {
	authz   identity.Authorizer
	checker outputshare.Checker
	auth    identity.Authenticator
	ws      tfe.WorkspaceService
	entries *testAudit
}

// outputHandlerOver returns the output handler over ports.
func outputHandlerOver(t *testing.T, ports outputPorts) *tfe.Handler {
	t.Helper()
	authz, checker, auth, ws, entries := ports.authz, ports.checker, ports.auth, ports.ws, ports.entries
	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  auth,
		Authorizer:     authz,
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     ws,
		OutputChecker:  checker,
		BaseURL:        baseurl.Resolver{},
		Audit:          entries,
		Gate:           nil,
		MaxStateBytes:  0,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
		Pools:          nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// Targets of the outputs routes in the stub: the list, an output of the
// current state version and an output of an older one.
const (
	outputsList    = "/api/v2/workspaces/ws-test123/current-state-version-outputs"
	outputsCurrent = "/api/v2/state-version-outputs/sv-test123."
	outputsOlder   = "/api/v2/state-version-outputs/sv-second123."
)

// readCase is one row of TestOutputRoutesDecideTheRead.
type readCase struct {
	name   string
	target string
	// deny holds the actions that the authorizer refuses.
	deny map[identity.Action]bool
	// encrypted is true when the client encrypted the current state version.
	encrypted bool
	want      int
	wantCode  string
}

// readRow returns a case that reads target with every grant and expects the
// status 200, and lets edit change it.
func readRow(name, target string, edit func(*readCase)) readCase {
	c := readCase{
		name: name, target: target, deny: map[identity.Action]bool{}, encrypted: false,
		want: http.StatusOK, wantCode: "",
	}
	edit(&c)

	return c
}

// without refuses the actions.
func (c *readCase) without(actions ...identity.Action) {
	for _, action := range actions {
		c.deny[action] = true
	}
}

// fails sets the expected status and the machine code of the error.
func (c *readCase) fails(status int, code string) {
	c.want, c.wantCode = status, code
}

func readCases() []readCase {
	const clientEncrypted = "workspace.client-encrypted"

	return []readCase{
		readRow("list: outputs grant", outputsList, func(*readCase) {}),
		readRow("list: unit:read does not replace unit:read-outputs", outputsList, func(c *readCase) {
			c.without(identity.ActionUnitReadOutputs)
			c.fails(http.StatusForbidden, "")
		}),
		readRow("list: outputs only reads", outputsList, func(c *readCase) {
			c.without(identity.ActionUnitRead, identity.ActionUnitReadSecrets)
		}),
		readRow("list: outputs only, client-encrypted state", outputsList, func(c *readCase) {
			c.encrypted = true
			c.without(identity.ActionUnitRead)
			c.fails(http.StatusConflict, clientEncrypted)
		}),
		readRow("list: unit:read holder, client-encrypted state", outputsList, func(c *readCase) {
			c.encrypted = true
		}),
		readRow("current plain output", outputsCurrent+"greeting", func(*readCase) {}),
		readRow("current plain output without unit:read-secrets", outputsCurrent+"greeting", func(c *readCase) {
			c.without(identity.ActionUnitReadSecrets)
		}),
		readRow("current sensitive output without unit:read-secrets", outputsCurrent+"secret", func(c *readCase) {
			c.without(identity.ActionUnitReadSecrets)
			c.fails(http.StatusForbidden, "")
		}),
		readRow("current sensitive output with unit:read-secrets", outputsCurrent+"secret", func(*readCase) {}),
		readRow("current sensitive output, unit:read alone", outputsCurrent+"secret", func(c *readCase) {
			c.without(identity.ActionUnitReadOutputs)
			c.fails(http.StatusForbidden, "")
		}),
		readRow("current output, client-encrypted state, outputs only", outputsCurrent+"greeting", func(c *readCase) {
			c.encrypted = true
			c.without(identity.ActionUnitRead)
			c.fails(http.StatusConflict, clientEncrypted)
		}),
		readRow("older output, outputs only", outputsOlder+"greeting", func(c *readCase) {
			c.without(identity.ActionUnitRead)
			c.fails(http.StatusForbidden, "")
		}),
		readRow("older output, unit:read holder", outputsOlder+"greeting", func(*readCase) {}),
		readRow(
			"older sensitive output, unit:read without unit:read-secrets",
			outputsOlder+"secret",
			func(c *readCase) {
				c.without(identity.ActionUnitReadSecrets)
				c.fails(http.StatusForbidden, "")
			},
		),
		readRow("older sensitive output, both grants", outputsOlder+"secret", func(*readCase) {}),
		readRow("older unknown output, outputs only", outputsOlder+"missing", func(c *readCase) {
			c.without(identity.ActionUnitRead)
			c.fails(http.StatusForbidden, "")
		}),
		readRow("older unknown output, unit:read holder", outputsOlder+"missing", func(c *readCase) {
			c.fails(http.StatusNotFound, "")
		}),
		readRow("unknown output", outputsCurrent+"missing", func(c *readCase) { c.fails(http.StatusNotFound, "") }),
	}
}

// TestOutputRoutesDecideTheRead proves the answer of the two outputs routes for
// a principal, one row for each way a read can end: the route table needs
// unit:read-outputs and unit:read does not replace it, the checker needs
// unit:read-secrets for a sensitive output of the current state version, an
// older state version needs unit:read, and a state that the client encrypted
// answers 409 to a caller of outputs only.
func TestOutputRoutesDecideTheRead(t *testing.T) {
	t.Parallel()

	for _, tt := range readCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			authz := selectiveAuthorizer{deny: tt.deny}

			states := stubStates{
				workspaces: olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}},
				encrypted:  "",
			}
			if tt.encrypted {
				states.encrypted = "sv-test123"
			}

			handler := newOutputHandler(t, authz, newTestOutputCheckerWith(t, authz, states))

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tt.target))

			checkReadAnswer(t, rec, tt)
		})
	}
}

// checkReadAnswer proves the status of the answer, and for an error the
// JSON:API document and the machine code.
func checkReadAnswer(t *testing.T, rec *httptest.ResponseRecorder, tt readCase) {
	t.Helper()

	if rec.Code != tt.want {
		t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
	}

	if tt.want == http.StatusOK {
		return
	}

	checkJSONAPIError(t, rec, tt.want)

	if tt.wantCode != "" && !strings.Contains(rec.Body.String(), `"code":"`+tt.wantCode+`"`) {
		t.Errorf("error body %s does not hold the code %q", rec.Body.String(), tt.wantCode)
	}
}

// TestOutputRoutesFailClosedWithoutAChecker proves that a handler without the
// checker answers 500 and no output on both outputs routes, for a read of the
// current state version.
func TestOutputRoutesFailClosedWithoutAChecker(t *testing.T) {
	t.Parallel()

	handler := newOutputHandler(t, allowAll(), nil)

	for _, target := range []string{
		"/api/v2/workspaces/ws-test123/current-state-version-outputs",
		"/api/v2/state-version-outputs/sv-test123.greeting",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, stateRequest(t, target))

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s answers %d, want 500", target, rec.Code)
		}

		if strings.Contains(rec.Body.String(), "greeting") || strings.Contains(rec.Body.String(), "hello") {
			t.Errorf("%s answered an output: %s", target, rec.Body.String())
		}
	}
}

// TestOutputRoutesHideTheCheckFromTheBody proves that the 409 of a state the
// client encrypted names the reason and neither the check nor the unit.
func TestOutputRoutesHideTheCheckFromTheBody(t *testing.T) {
	t.Parallel()

	authz := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
	states := stubStates{
		workspaces: sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}},
		encrypted:  "sv-test123",
	}
	handler := newOutputHandler(t, authz, newTestOutputCheckerWith(t, authz, states))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, stateRequest(t, "/api/v2/workspaces/ws-test123/current-state-version-outputs"))

	var doc jsonAPIErrorDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if rec.Code != http.StatusConflict || len(doc.Errors) != 1 {
		t.Fatalf("status = %d, errors = %d; want 409 and one error", rec.Code, len(doc.Errors))
	}

	for _, leak := range []string{"client-encrypted check", "acme/web", "ws-test123", "opentofu:"} {
		if strings.Contains(doc.Errors[0].Detail, leak) {
			t.Errorf("detail %q leaks %q", doc.Errors[0].Detail, leak)
		}
	}

	if !strings.Contains(doc.Errors[0].Detail, "client encrypted the state") {
		t.Errorf("detail %q does not name the reason", doc.Errors[0].Detail)
	}
}

// jobTokenAuthenticator authenticates the test token as a job token.
type jobTokenAuthenticator struct{}

func (jobTokenAuthenticator) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, raw)
	if err != nil {
		return identity.Principal{}, err
	}

	p.Credential = identity.CredentialJobToken
	p.JobID = "job-1"
	p.TokenExpiresAt = time.UnixMilli(1_790_000_000_000).Add(time.Hour)
	jobattempt.Bind(ctx, p.JobID, identity.NewJobAttempt("op-1", 1))

	return p, nil
}

// TestOutputRoutesKeepWholeStateChecksForAJobToken proves that a job token
// needs unit:read and unit:read-secrets for a sensitive output when the
// checker has no job path.
func TestOutputRoutesKeepWholeStateChecksForAJobToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target string
		deny   identity.Action
		want   int
	}{
		{"list with every grant", "/api/v2/workspaces/ws-test123/current-state-version-outputs", "", http.StatusOK},
		{
			"list without unit:read", "/api/v2/workspaces/ws-test123/current-state-version-outputs",
			identity.ActionUnitRead, http.StatusForbidden,
		},
		{"sensitive output with every grant", "/api/v2/state-version-outputs/sv-test123.secret", "", http.StatusOK},
		{
			"sensitive output without unit:read-secrets", "/api/v2/state-version-outputs/sv-test123.secret",
			identity.ActionUnitReadSecrets, http.StatusForbidden,
		},
		{
			"plain output without unit:read", "/api/v2/state-version-outputs/sv-test123.greeting",
			identity.ActionUnitRead, http.StatusForbidden,
		},
		{
			"unknown output without unit:read", "/api/v2/state-version-outputs/sv-test123.missing",
			identity.ActionUnitRead, http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			authz := selectiveAuthorizer{deny: map[identity.Action]bool{}}
			if tt.deny != "" {
				authz.deny[tt.deny] = true
			}

			workspaces := olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}}

			handler, err := tfe.NewHandler(tfe.Config{
				Registry:       nil,
				Authenticator:  jobTokenAuthenticator{},
				Authorizer:     authz,
				AddressGate:    nil,
				Logger:         slog.New(slog.DiscardHandler),
				Namespaces:     newTestNamespaces(t),
				Workspaces:     workspaces,
				OutputChecker:  newTestOutputChecker(t, authz, workspaces),
				BaseURL:        baseurl.Resolver{},
				Audit:          newTestAudit(),
				Gate:           nil,
				MaxStateBytes:  0,
				OnAuditFailure: nil,
				DenialLimiter:  nil,
				Sessions:       nil,
				SessionPolicy:  nil,
				StateGuard:     stategate.Off("the test keeps no gates"),
				Placer:         testPlacer(),
				Pools:          nil,
			})
			if err != nil {
				t.Fatalf("handler: %v", err)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tt.target))

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// TestStateVersionListOutputsOnlyIsForbidden proves that a caller with
// unit:read-outputs and not unit:read gets 403 from the routes that answer a
// whole state, and not the 404 of a workspace that does not exist: that caller
// reads the outputs of the workspace and knows that it exists. A caller with
// neither action gets 404 from the same routes.
func TestStateVersionListOutputsOnlyIsForbidden(t *testing.T) {
	t.Parallel()

	targets := []string{
		"/api/v2/state-versions?filter[organization][name]=acme&filter[workspace][name]=web",
		"/api/v2/workspaces/ws-test123/current-state-version",
		"/api/v2/state-versions/sv-test123",
		"/api/v2/state-versions/sv-test123/download",
	}

	tests := []struct {
		name string
		deny map[identity.Action]bool
		want int
	}{
		{
			name: "outputs only",
			deny: map[identity.Action]bool{identity.ActionUnitRead: true}, want: http.StatusForbidden,
		},
		{
			name: "no read of any kind",
			deny: map[identity.Action]bool{identity.ActionUnitRead: true, identity.ActionUnitReadOutputs: true},
			want: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		for _, target := range targets {
			t.Run(tt.name+" "+target, func(t *testing.T) {
				t.Parallel()

				handler := newStateHandler(t, selectiveAuthorizer{deny: tt.deny})

				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, stateRequest(t, target))

				checkJSONAPIError(t, rec, tt.want)
			})
		}
	}
}

// unknownProducerStates answers every read of a latest state with the error
// of a producer that the check refuses, as a workspace deleted between the
// resolve of the route and the check does.
type unknownProducerStates struct{}

func (unknownProducerStates) Latest(context.Context, identity.Object) (outputshare.State, error) {
	return outputshare.State{ID: "", ClientEncrypted: false},
		fmt.Errorf("read of the outputs of opentofu:acme/web denied by the producer check: %w",
			outputshare.ErrUnknownProducer)
}

// TestOutputRoutesAnswerAHiddenProducerAsAnUnknownWorkspace proves that the
// 404 of a producer that the check refuses has the whole body of the 404 of a
// workspace that does not exist: no detail names the check or the producer.
func TestOutputRoutesAnswerAHiddenProducerAsAnUnknownWorkspace(t *testing.T) {
	t.Parallel()

	authz := selectiveAuthorizer{deny: nil}
	hidden := newOutputHandler(t, authz, newTestOutputCheckerWith(t, authz, unknownProducerStates{}))
	plain := newOutputHandler(t, authz, newTestOutputCheckerWith(t, authz, stubStates{
		workspaces: stubWorkspaces{}, encrypted: "",
	}))

	hiddenRec := httptest.NewRecorder()
	hidden.ServeHTTP(hiddenRec, stateRequest(t, "/api/v2/workspaces/ws-test123/current-state-version-outputs"))

	missingRec := httptest.NewRecorder()
	plain.ServeHTTP(missingRec, stateRequest(t, "/api/v2/workspaces/ws-missing/current-state-version-outputs"))

	if hiddenRec.Code != http.StatusNotFound || missingRec.Code != http.StatusNotFound {
		t.Fatalf("status = %d and %d, want 404 for both", hiddenRec.Code, missingRec.Code)
	}

	if hiddenRec.Body.String() != missingRec.Body.String() {
		t.Errorf("hidden body = %q, want the body of an unknown workspace %q",
			hiddenRec.Body.String(), missingRec.Body.String())
	}
}

type outputJobs struct {
	job.Store

	ref      *job.TriggerRef
	consumer identity.Object
}

func (s outputJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != "job-1" {
		return job.Job{}, job.ErrNotFound
	}
	var j job.Job
	j.ID = id
	j.Spec.Unit = s.consumer
	j.State = job.StateRunning
	j.StartedBy = "tester"
	j.Source = job.SourceAPI
	j.Trigger = s.ref
	return j, nil
}

type outputUnits struct{ inventory.Reader }

func (outputUnits) GetUnit(_ context.Context, id string) (inventory.Entry, error) {
	var e inventory.Entry
	e.UnitID, e.Namespace = id, "acme"
	switch id {
	case "ws-test123":
		e.Tool, e.Name = "opentofu", "web"
	case "stk-1":
		e.Tool, e.Name = "pulumi", "project/dev"
	default:
		return inventory.Entry{}, inventory.ErrUnitNotFound
	}
	return e, nil
}

type outputRules struct {
	outputshare.Store

	// shares is the selection of the rule, and nil shares each plain output.
	shares  *outputshare.Selection
	missing bool
}

func (s outputRules) Find(_ context.Context, p, c outputshare.Placement) ([]outputshare.Rule, error) {
	if s.missing || p.Unit.UnitID() != "ws-test123" || c.Unit.UnitID() != "stk-1" {
		return nil, outputshare.ErrNoRule
	}
	shares := outputshare.AllPlain()
	if s.shares != nil {
		shares = *s.shares
	}
	return []outputshare.Rule{{
		CreatedAt: time.Time{},
		ID:        "rule-1",
		CreatedBy: "admin",
		Producer:  p.Unit,
		Consumer: outputshare.Consumer{
			Kind:      outputshare.ConsumerUnit,
			Namespace: c.Unit.Namespace(),
			ID:        c.Unit.UnitID(),
		},
		Shares:  shares,
		Version: 1,
	}}, nil
}

func sharedJobChecker(
	t *testing.T,
	auth identity.Authorizer,
	ns namespace.Name,
	failure error,
) *outputsharesvc.Checker {
	t.Helper()
	checker, _ := sharedJobCheckerWithAudit(t, auth, ns, failure)
	return checker
}

// sharedJobCheckerWithAudit returns a checker for a job of namespace ns and
// the audit store of the checker.
func sharedJobCheckerWithAudit(
	t *testing.T,
	auth identity.Authorizer,
	ns namespace.Name,
	failure error,
) (*outputsharesvc.Checker, *memAuditStore) {
	t.Helper()
	rules := outputRules{
		Store:   nil,
		shares:  nil,
		missing: errors.Is(failure, identity.ErrDenied) || errors.Is(failure, outputsharesvc.ErrJobReadLimited),
	}
	checker, entries := sharedJobCheckerOver(t, auth, ns, rules, nil)
	if errors.Is(failure, outputsharesvc.ErrJobReadAudit) {
		entries.err = failure
	}
	return checker, entries
}

// sharedJobCheckerOver returns a checker for a job of namespace ns over the
// rule store rules, and the audit store of the checker.
func sharedJobCheckerOver(
	t *testing.T,
	auth identity.Authorizer,
	ns namespace.Name,
	rules outputshare.Store,
	ref *job.TriggerRef,
) (*outputsharesvc.Checker, *memAuditStore) {
	t.Helper()
	consumer, err := identity.UnitObject("pulumi", ns, "project/dev")
	if err != nil {
		t.Fatal(err)
	}
	reads, err := outputsharesvc.NewJobReads(
		outputJobs{Store: nil, ref: ref, consumer: consumer.WithUnitID("stk-1")},
		outputUnits{Reader: nil},
		new(collection.Service),
		rules,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	entries := new(memAuditStore)
	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads:   reads,
		Authorizer: auth,
		Namespaces: newTestNamespaces(t),
		Audit:      entries,
		Logger:     slog.New(slog.DiscardHandler),
		Now:        func() time.Time { return time.UnixMilli(1_790_000_000_000) },
		States:     stubStates{workspaces: sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}, encrypted: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	return checker, entries
}

func TestSharedJobOutputRoutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		target  string
		failure error
		want    int
	}{
		{"current list", outputsList, nil, http.StatusOK},
		{"current plain", outputsCurrent + "greeting", nil, http.StatusOK},
		{"current sensitive that no rule names", outputsCurrent + "secret", nil, http.StatusNotFound},
		{"missing rule", outputsCurrent + "greeting", identity.ErrDenied, http.StatusForbidden},
		{"hidden name", outputsCurrent + "missing", identity.ErrDenied, http.StatusForbidden},
		{"older version", outputsOlder + "greeting", nil, http.StatusForbidden},
		{"limited", outputsList, outputsharesvc.ErrJobReadLimited, http.StatusTooManyRequests},
		{"audit outage", outputsList, outputsharesvc.ErrJobReadAudit, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
			handler := outputHandlerWithAuth(
				t,
				auth,
				sharedJobChecker(t, auth, "acme", tc.failure),
				jobTokenAuthenticator{},
			)
			if tc.want == http.StatusTooManyRequests {
				first := httptest.NewRecorder()
				handler.ServeHTTP(first, stateRequest(t, tc.target))
				if first.Code != http.StatusForbidden {
					t.Fatalf("first denial = %d", first.Code)
				}
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tc.target))
			if strings.Contains(rec.Body.String(), "s3cr3t") {
				t.Fatal("shared a secret value")
			}
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestSharedJobHidesAnotherNamespaceBeforeCheckingGrants(t *testing.T) {
	t.Parallel()
	auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitReadOutputs: true}}
	checker, entries := sharedJobCheckerWithAudit(t, auth, "other", nil)
	handler := outputHandlerWithAuth(t, auth, checker, jobTokenAuthenticator{})
	for _, target := range []string{outputsList, outputsCurrent + "greeting"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, stateRequest(t, target))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
		}
	}

	// The first refusal writes a denied entry; the budget of the job holds
	// the second back and keeps its count. The job sees none of it.
	entries.mu.Lock()
	defer entries.mu.Unlock()
	if len(entries.entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries.entries)
	}
	e := entries.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.JobID == "" ||
		!strings.Contains(e.Reason, "check "+outputshare.CheckCaller+" for job "+e.JobID) {
		t.Fatalf("refusal entry: %+v", e)
	}
}

// removableRules is the rule of outputRules until the load of the state
// removes it.
type removableRules struct {
	outputRules

	removed *atomic.Bool
}

func (s removableRules) Find(ctx context.Context, p, c outputshare.Placement) ([]outputshare.Rule, error) {
	if s.removed.Load() {
		return nil, outputshare.ErrNoRule
	}
	return s.outputRules.Find(ctx, p, c)
}

// removingWorkspaces removes the sharing rule each time the handler loads a
// state version, as an administrator who removes the rule during the load.
type removingWorkspaces struct {
	olderStateWorkspaces

	removed *atomic.Bool
}

func (w removingWorkspaces) Current(ctx context.Context, id workspace.ID) (workspace.StateVersion, error) {
	sv, err := w.olderStateWorkspaces.Current(ctx, id)
	w.removed.Store(true)
	return sv, err
}

func (w removingWorkspaces) ReadState(
	ctx context.Context, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	sv, err := w.olderStateWorkspaces.ReadState(ctx, id)
	w.removed.Store(true)
	return sv, err
}

// TestSharedJobReadChecksTheRuleAfterTheLoad removes the sharing rule while
// the handler loads the state version. The sharing check runs after the load,
// so the read is refused and no value leaves the server. With the rule in
// place, the same read is allowed.
func TestSharedJobReadChecksTheRuleAfterTheLoad(t *testing.T) {
	t.Parallel()
	for _, target := range []string{outputsList, outputsCurrent + "greeting"} {
		for _, remove := range []bool{false, true} {
			auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
			removed := new(atomic.Bool)
			rules := removableRules{Store: nil, shares: nil, missing: false, removed: removed}
			checker, _ := sharedJobCheckerOver(t, auth, "acme", rules, nil)
			ws := olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}}
			var port tfe.WorkspaceService = ws
			if remove {
				port = removingWorkspaces{olderStateWorkspaces: ws, removed: removed}
			}
			handler := outputHandlerOver(t, outputPorts{
				authz: auth, checker: checker, auth: jobTokenAuthenticator{}, ws: port, entries: newTestAudit(),
			})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, target))
			want := http.StatusOK
			if remove {
				want = http.StatusForbidden
			}
			if rec.Code != want || (remove && strings.Contains(rec.Body.String(), "hello")) {
				t.Fatalf("%s, rule removed %t: status = %d, want %d: %s", target, remove, rec.Code, want, rec.Body)
			}
		}
	}
}

func TestOutputReadRecordsRequest(t *testing.T) {
	t.Parallel()
	auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
	states := stubStates{
		workspaces: sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}},
		encrypted:  "sv-test123",
	}
	entries := newTestAudit()
	handler := outputHandlerWithAudit(t, auth, newTestOutputCheckerWith(t, auth, states), tokenAuthenticator{}, entries)
	for range 3 {
		req := stateRequest(t, outputsList)
		req = req.WithContext(requestid.WithContext(req.Context(), "tfe-request"))
		req.Header.Set("User-Agent", "tfe-reader")
		req.RemoteAddr = "192.0.2.88:8080"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if len(entries.entries) != 1 || entries.entries[0].RequestID != "tfe-request" ||
		entries.entries[0].SourceIP != "192.0.2.88" ||
		entries.entries[0].UserAgent != "tfe-reader" {
		t.Fatalf("audit = %+v", entries.entries)
	}
}

// TestJobAbsenceIsRecorded sends a job read of a workspace and of a state
// version that do not exist. Each answers the 404 of an unknown object and
// writes one denied entry with the check producer in the namespace of the
// job. A person who asks the same gets the 404 and no entry from this path.
func TestJobAbsenceIsRecorded(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/api/v2/workspaces/ws-nosuch00000/current-state-version-outputs",
		"/api/v2/state-version-outputs/sv-nosuch0000.greeting",
	} {
		if got := absenceEntries(t, target, tokenAuthenticator{}); len(got) != 0 {
			t.Fatalf("%s, person: entries = %+v", target, got)
		}
		got := absenceEntries(t, target, jobTokenAuthenticator{})
		if len(got) != 1 {
			t.Fatalf("%s, job: entries = %+v, want one", target, got)
		}
		e := got[0]
		if e.Namespace != "acme" || e.Outcome != audit.OutcomeDenied || e.JobID != "job-1" ||
			!strings.Contains(e.Reason, "check "+outputshare.CheckProducer+" for job job-1") ||
			!strings.Contains(e.Reason, "nosuch") || !strings.Contains(e.Reason, "namespace (unknown)") {
			t.Fatalf("%s, job: entry %+v", target, e)
		}
	}
}

// absenceEntries sends target with the credential of authn to a handler whose
// job belongs to acme. It requires the 404 of an unknown object and returns
// the audit entries of the checker.
func absenceEntries(t *testing.T, target string, authn identity.Authenticator) []audit.Entry {
	t.Helper()
	auth := selectiveAuthorizer{deny: nil}
	checker, entries := sharedJobCheckerWithAudit(t, auth, "acme", nil)
	handler := outputHandlerWithAuth(t, auth, checker, authn)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, stateRequest(t, target))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "job-1") {
		t.Fatalf("%s: status = %d: %s", target, rec.Code, rec.Body)
	}
	entries.mu.Lock()
	defer entries.mu.Unlock()
	return append([]audit.Entry(nil), entries.entries...)
}

// refusalSpy is an output checker whose RecordJobRefusal records each call
// and has no check of its own, so a test of the route sees the route's check
// alone.
type refusalSpy struct {
	outputshare.Checker

	mu    sync.Mutex
	calls []string
}

func (s *refusalSpy) RecordJobRefusal(_ context.Context, p identity.Principal, _, id, check string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, p.Subject+" "+id+" "+check)
}

func (s *refusalSpy) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// TestJobAbsenceRecordNeedsAJobOnAnOutputsRoute sends absent objects to a
// handler whose recorder records every call. Only a job on a route that
// declares unit:read-outputs reaches the recorder: a person on that route and
// a job on another route do not.
func TestJobAbsenceRecordNeedsAJobOnAnOutputsRoute(t *testing.T) {
	t.Parallel()
	const outputsTarget = "/api/v2/workspaces/ws-nosuch00000/current-state-version-outputs"
	for _, tc := range []struct {
		name   string
		authn  identity.Authenticator
		target string
		want   int
	}{
		{"job on an outputs route", jobTokenAuthenticator{}, outputsTarget, 1},
		{"person on an outputs route", tokenAuthenticator{}, outputsTarget, 0},
		{"job on a workspace route", jobTokenAuthenticator{}, "/api/v2/workspaces/ws-nosuch00000", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &refusalSpy{Checker: nil, mu: sync.Mutex{}, calls: nil}
			handler := outputHandlerWithAuth(t, selectiveAuthorizer{deny: nil}, spy, tc.authn)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tc.target))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			if got := spy.recorded(); len(got) != tc.want {
				t.Fatalf("recorder calls = %v, want %d", got, tc.want)
			}
		})
	}
}

// A live manual job with an allowed starter and a sharing rule cannot
// read when the server cannot check the current trigger saver.
func TestSharedJobHidesUnavailableSaver(t *testing.T) {
	t.Parallel()
	for _, target := range []string{outputsList, outputsCurrent + "greeting", outputsCurrent + "missing"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
			checker, entries := sharedJobCheckerOver(
				t,
				auth,
				"acme",
				outputRules{Store: nil, shares: nil, missing: false},
				&job.TriggerRef{ID: "trg-1", Saver: "old-saver"},
			)
			handler := outputHandlerWithAuth(t, auth, checker, jobTokenAuthenticator{})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, target))
			if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "old-saver") ||
				strings.Contains(rec.Body.String(), "trg-1") {
				t.Fatalf("want hidden refusal, status %d", rec.Code)
			}
			entries.mu.Lock()
			defer entries.mu.Unlock()
			if len(entries.entries) != 1 || entries.entries[0].Outcome != audit.OutcomeDenied ||
				entries.entries[0].JobID != "job-1" ||
				!strings.Contains(entries.entries[0].Reason, outputshare.CheckGrant) {
				t.Fatal("want one grant denial for the job")
			}
		})
	}
}
