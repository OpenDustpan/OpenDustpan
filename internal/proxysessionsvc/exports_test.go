package proxysessionsvc_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/rulestore"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
)

const syntheticProfile = `schemaVersion: 1
values:
  token: { $secret: syntheticCanary }
  user: synthetic
  cert: syntheticCertificate
exports:
  proxy:
    header: { type: header, name: Authorization, value: "${ values.token }" }
    basic: { type: basic, user: "${ values.user }", password: "${ values.token }" }
    query: { type: query, name: api_key, value: "${ values.token }" }
    client: { type: client-certificate, certificate: "${ values.cert }", key: "${ values.token }" }
    root: { type: ca, certificates: "${ values.cert }" }
`

func TestProxyExportTypes(t *testing.T) {
	t.Parallel()

	doc, err := profile.ParseDocument([]byte(syntheticProfile))
	if err != nil {
		t.Fatalf("parse synthetic profile: %v", err)
	}

	one := []*profile.Document{doc}
	for _, tc := range []struct {
		name, credential, client, trust string
		docs                            []*profile.Document
		valid                           bool
	}{
		{"header", "header", "client", "root", one, true},
		{"basic", "basic", "", "system", one, true},
		{"query", "query", "", "system", one, true},
		{"no reference", "", "", "system", nil, true},
		{"wrong credential", "client", "client", "root", one, false},
		{"wrong certificate", "basic", "header", "root", one, false},
		{"wrong trust", "query", "client", "client", one, false},
		{"case", "Header", "", "system", one, false},
		{"duplicate", "query", "", "system", []*profile.Document{doc, doc}, false},
		{"invalid document", "header", "", "system", []*profile.Document{doc, nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rule jobproxy.Rule
			rule.Credential, rule.ClientCertificate, rule.ServerTrust = tc.credential, tc.client, tc.trust
			sets := []jobproxy.RuleSet{{Rules: []jobproxy.Rule{rule}}}
			got := proxysessionsvc.CheckProxyExports(sets, tc.docs)
			if tc.valid && got != nil || !tc.valid && !errors.Is(got, jobproxy.ErrCredential) {
				t.Errorf("check = %v, want valid = %t", got, tc.valid)
			}
		})
	}
}

func TestProxyExportAssignment(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"credential", "clientCertificate", "serverTrust"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			doc := strings.Replace(
				rulesDoc("rulecanary", "hostcanary.example.com", "/v1/**"),
				`"mode"`,
				`"`+field+`":"exportcanary","mode"`,
				1,
			)
			f.rules.set(rulestore.Scope{Namespace: nsAcme, UnitID: ""}, doc)
			got, err := f.svc.Assignment(t.Context(), assignmentRequest(runner.SessionKindProxy, pool(poolA, nsAcme)))
			if !errors.Is(err, jobproxy.ErrCredential) || !errors.Is(err, proxysessionsvc.ErrRulesNotRenderable) ||
				strings.Contains(err.Error(), "canary") {
				t.Error("want a fixed credential refusal")
			}
			if got.Rules != nil || got.RulesDigest != "" || got.UpstreamURL != "" {
				t.Error("assignment released")
			}
		})
	}
}
