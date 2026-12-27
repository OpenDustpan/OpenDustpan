package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

// namedRule is a rule store with one rule of the producer for each unit of its
// namespace.
type namedRule struct {
	outputshare.Store

	shares outputshare.Selection
}

func (s namedRule) Find(_ context.Context, p, c outputshare.Placement) ([]outputshare.Rule, error) {
	return []outputshare.Rule{{
		CreatedAt: time.Time{}, ID: "rule-1", CreatedBy: "alice", Producer: p.Unit,
		Consumer: outputshare.Consumer{
			Kind: outputshare.ConsumerNamespace, Namespace: c.Unit.Namespace(), ID: "",
		},
		Shares: s.shares, Version: 1,
	}}, nil
}

// TestJobReadsNamedOutputs reads the outputs route as a job of another unit, for
// a producer of each tool. The answer holds only what the rule shares.
func TestJobReadsNamedOutputs(t *testing.T) {
	t.Parallel()

	named := func(plain, secret []string) outputshare.Selection {
		s, err := outputshare.OnlyNamed(plain, secret)
		if err != nil {
			t.Fatalf("OnlyNamed: %v", err)
		}

		return s
	}

	for _, tt := range []struct {
		name   string
		shares outputshare.Selection
		want   string
	}{
		{"each plain", outputshare.AllPlain(), `"outputs":[{"name":"greeting","secret":false,"value":"hello"}]`},
		{"another name", named([]string{"zone"}, nil), `"outputs":[]`},
		{"a secret in the plain list", named([]string{"token"}, nil), `"outputs":[]`},
		{"a named secret", named(nil, []string{"token"}), `"outputs":[{"name":"token","secret":true}]`},
	} {
		for _, target := range []string{outputsTofu, outputsPulumi} {
			t.Run(tt.name+", "+target, func(t *testing.T) {
				t.Parallel()

				f := newRuleOutputsFixture(t, "acme", namedRule{Store: nil, shares: tt.shares})

				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
				req.Header.Set("Authorization", "token job-token")

				rec := httptest.NewRecorder()
				f.handler.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tt.want) ||
					strings.Contains(rec.Body.String(), "s3cr3t") {
					t.Fatalf("status = %d: %s, want 200 with %s", rec.Code, rec.Body, tt.want)
				}
			})
		}
	}
}

// TestJobReadStateMoved proves that a job gets no value when a new state comes in
// during the load, and that no entry says that it read a state.
func TestJobReadStateMoved(t *testing.T) {
	t.Parallel()

	f := newRuleOutputsFixture(t, "acme", namedRule{Store: nil, shares: outputshare.AllPlain()})
	f.source.after = func() { f.states.stateID = "state-2" }

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, outputsTofu, http.NoBody)
	req.Header.Set("Authorization", "token job-token")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "hello") {
		t.Fatalf("status = %d: %s, want 409 with no value", rec.Code, rec.Body)
	}

	if len(f.audit.entries) != 0 {
		t.Errorf("entries = %+v, want none", f.audit.entries)
	}
}
