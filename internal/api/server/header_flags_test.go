package server_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/pkg/backup"
)

// checkHeaderFlags runs the check of the header flags for each operation. An
// operation with a flag and no scenario fails, so a new flag cannot enter
// without a check. A write operation with no scenario fails too, because the
// check of the "no flag" direction needs a scenario. Only a read with no flag
// and no scenario is skipped.
func checkHeaderFlags(t *testing.T, ops []apidesc.Operation, scenarios map[string]headertest.Scenario) {
	t.Helper()

	for i := range ops {
		op := &ops[i]

		scenario, ok := scenarios[op.ID]
		if !ok {
			if headertest.Flagged(*op) || headertest.Writes(*op) {
				t.Errorf("%s sets a header flag or writes, and has no scenario", op.ID)
			}

			continue
		}

		t.Run(op.ID, func(t *testing.T) {
			t.Parallel()

			// The installation adapter ignores a key on a route that does not
			// take it, so the test does not check for a refusal.
			headertest.Check(t, *op, scenario, headertest.Options{RefusesKey: false})
		})
	}
}

// TestHeaderFlagsMatchTheHandler proves that the header flags of the
// operations of the approvals and of the preferences match what the handler
// does with the header.
func TestHeaderFlagsMatchTheHandler(t *testing.T) {
	t.Parallel()

	scenarios := approvalScenarios()
	maps.Copy(scenarios, preferenceScenarios())
	maps.Copy(scenarios, settingsScenarios())
	maps.Copy(scenarios, gateObjectScenarios())

	scenarios["installGatePack"] = installPackScenario

	maps.Copy(scenarios, backupScenarios())
	maps.Copy(scenarios, auditChainScenarios())
	maps.Copy(scenarios, maintenanceScenarios())
	maps.Copy(scenarios, ownTokenScenarios())
	maps.Copy(scenarios, proxyRuleScenarios())
	maps.Copy(scenarios, agreementScenarios())

	_, h := newGateHandler(t, adminGatesAndInstallation())

	checkHeaderFlags(t, h.env.handler.Operations(), scenarios)
}

// proxyRuleScenarios returns the scenarios of the proxy rule set operations.
func proxyRuleScenarios() map[string]headertest.Scenario {
	scenario := func(method, target string) headertest.Scenario {
		return func(t *testing.T) headertest.Probe {
			t.Helper()

			g := newGateEnv(t, proxyAdmin())

			saved := putProxy(t, g, target, proxyRuleDoc, "")
			wantStatus(t, saved, http.StatusOK)

			body := ""
			if method == http.MethodPut {
				body = proxyOtherDoc
			}

			etag := saved.Header().Get("ETag")

			return headertest.Probe{
				ETag: etag,
				Send: func(headers map[string]string) headertest.Answer {
					// The ETag is a digest, so the stale value that the check makes
					// is not a digest. Send a digest that no set has instead.
					ifMatch := headers["If-Match"]
					if ifMatch != "" && ifMatch != etag {
						ifMatch = `"` + strings.Repeat("0", 64) + `"`
					}

					rec := serveProxy(t, g, proxyCall{
						method: method, target: target, body: body, contentType: "application/json",
						ifMatch: ifMatch,
					})

					return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
				},
				Replayed: nil,
			}
		}
	}

	return map[string]headertest.Scenario{
		"getNamespaceProxyRules":  scenario(http.MethodGet, proxyNSPath),
		"saveNamespaceProxyRules": scenario(http.MethodPut, proxyNSPath),
		"getUnitProxyRules":       scenario(http.MethodGet, proxyUnitURL),
		"saveUnitProxyRules":      scenario(http.MethodPut, proxyUnitURL),
	}
}

// approvalScenarios returns the scenarios of the approval operations.
func approvalScenarios() map[string]headertest.Scenario {
	const rule = `{"count":1,"approvers":{"groups":["ops"]}}`

	var (
		def     = gateBase + "acme" + gateDefault
		rules   = gateBase + "acme" + gateRulesURL
		ruleURL = rules + "/ops"
	)

	// scenario builds a handler with a default and a rule, and sends the
	// request of the operation. The ETag is the one that the write of etagOf
	// answered.
	scenario := func(method, target, body, etagOf string) headertest.Scenario {
		return func(t *testing.T) headertest.Probe {
			t.Helper()

			_, h := newGateHandler(t, adminGates())

			tags := map[string]string{}

			for url, doc := range map[string]string{def: platformDefault, ruleURL: rule} {
				put := serveGate(t, h, gateCall{http.MethodPut, url, doc, ""})
				wantStatus(t, put, http.StatusOK)

				tags[url] = put.Header().Get("ETag")
			}

			return headertest.Probe{
				ETag: tags[etagOf],
				Send: func(headers map[string]string) headertest.Answer {
					rec := serveGate(t, keyedGate{h: h, key: headers["Idempotency-Key"]},
						gateCall{method, target, body, headers["If-Match"]})

					return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
				},
				Replayed: nil,
			}
		}
	}

	return map[string]headertest.Scenario{
		"getApprovalDefault":    scenario(http.MethodGet, def, "", def),
		"setApprovalDefault":    scenario(http.MethodPut, def, platformDefault, def),
		"deleteApprovalDefault": scenario(http.MethodDelete, def, "", def),
		"listApprovalRules":     scenario(http.MethodGet, rules, "", ruleURL),
		"getApprovalRule":       scenario(http.MethodGet, ruleURL, "", ruleURL),
		"setApprovalRule":       scenario(http.MethodPut, ruleURL, rule, ruleURL),
		"deleteApprovalRule":    scenario(http.MethodDelete, ruleURL, "", ruleURL),
	}
}

// preferenceScenarios returns the scenarios of the preference operations.
func preferenceScenarios() map[string]headertest.Scenario {
	scenario := func(method, body string) headertest.Scenario {
		return func(t *testing.T) headertest.Probe {
			t.Helper()

			e := newPrefsEnv(t)

			current := e.get(t, tokenTester)
			if current.status != http.StatusOK {
				t.Fatalf("read the preferences = %d %s, want 200", current.status, current.body)
			}

			return headertest.Probe{
				ETag: current.header.Get("ETag"),
				Send: func(headers map[string]string) headertest.Answer {
					contentType := ""
					if body != "" {
						contentType = prefsPatchType
					}

					got := e.callIf(t, prefsCall{
						token: tokenTester, method: method, contentType: contentType, body: body,
						ifMatch: headers["If-Match"],
					})

					return headertest.Answer{Status: got.status, Header: got.header, Body: got.body}
				},
				Replayed: nil,
			}
		}
	}

	return map[string]headertest.Scenario{
		"getPreferences":    scenario(http.MethodGet, ""),
		"updatePreferences": scenario(http.MethodPatch, `{"theme":"terminal"}`),
	}
}

// gateScenarioScope is one scope level of gateObjectScenarios.
type gateScenarioScope struct {
	infix, base string
	hasDefault  bool
}

// skips reports whether the scenarios of the resource res are not those of the
// scope: the namespace approval operations have their own scenarios, and the
// installation holds no approval default.
func (sc gateScenarioScope) skips(res gateScenarioResource) bool {
	namespaceApproval := sc.infix == "" && (res.segment == "approval-rules" || res.single)

	return namespaceApproval || (res.single && !sc.hasDefault)
}

// gateScenarioResource is one kind of object of gateObjectScenarios.
type gateScenarioResource struct {
	plural, singular, segment, doc string
	single                         bool
}

// gateScenarioScopes returns the four scope levels of the gate routes.
func gateScenarioScopes() []gateScenarioScope {
	return []gateScenarioScope{
		{"", gateBase + "acme", true},
		{"Collection", gateBase + "acme/collections/payments", true},
		{"Unit", gateBase + "acme/units/by-name/opentofu/net", true},
		{"Installation", installationBase, false},
	}
}

// gateScenarioResources returns the kinds of object that a scope holds.
func gateScenarioResources() []gateScenarioResource {
	const (
		gateDoc = `{"decisionPoint":"state.write","condition":"context.operation.kind == \"write\"",` +
			`"outcome":"deny","message":"Writes are frozen","mode":"enforce"}`
		limitDoc = `{"policy":"forbid (principal, action == OpenDustpan::Action::\"unit:write\", resource);"}`
		ruleDoc  = `{"count":1,"approvers":{"groups":["ops"]}}`
	)

	return []gateScenarioResource{
		{"Gates", "Gate", "gates", gateDoc, false},
		{"AccessLimits", "AccessLimit", "access-limits", limitDoc, false},
		{"ApprovalRules", "ApprovalRule", "approval-rules", ruleDoc, false},
		{"", "ApprovalDefault", "approval-default", platformDefault, true},
		{"PathSets", "PathSet", "path-sets", networkSetDoc, false},
		{"OwnershipRules", "OwnershipRule", "ownership-rules", ownersDoc, false},
	}
}

// gateObjectScenarios returns the scenarios of the gate, access limit,
// approval rule, approval default and path set operations of the four scope levels. The
// operations of the approval rules and the approval default of the namespace
// have their own scenarios in approvalScenarios.
func gateObjectScenarios() map[string]headertest.Scenario {
	out := map[string]headertest.Scenario{}

	for _, sc := range gateScenarioScopes() {
		for _, res := range gateScenarioResources() {
			if sc.skips(res) {
				continue
			}

			list := sc.base + "/" + res.segment
			item := list + "/seed"

			if res.single {
				item = list
			}

			if !res.single {
				out["list"+sc.infix+res.plural] = gateObjectScenario(item, res.doc, http.MethodGet, list, "")
			}

			out["get"+sc.infix+res.singular] = gateObjectScenario(item, res.doc, http.MethodGet, item, "")
			out["set"+sc.infix+res.singular] = res.putScenario(item, list+"/new")
			out["delete"+sc.infix+res.singular] = gateObjectScenario(item, res.doc, http.MethodDelete, item, "")
		}
	}

	return out
}

// putScenario returns the scenario of the PUT of res. A path set and an ownership
// rule need If-Match for a replace, so created makes a new one.
func (res gateScenarioResource) putScenario(seed, created string) headertest.Scenario {
	switch res.segment {
	case "path-sets", "ownership-rules":
		return createOrReplaceScenario(seed, created, res.doc)
	default:
		return gateObjectScenario(seed, res.doc, http.MethodPut, seed, res.doc)
	}
}

// installPackScenario sends an install of a starter pack in a namespace with
// no gate.
func installPackScenario(t *testing.T) headertest.Probe {
	t.Helper()

	_, h := newGateHandler(t, adminGates())

	return headertest.Probe{
		ETag: "",
		Send: func(headers map[string]string) headertest.Answer {
			rec := serveGate(
				t,
				keyedGate{h: h, key: headers["Idempotency-Key"]},
				gateCall{http.MethodPost, gateBase + packInstall, "", headers["If-Match"]},
			)

			return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
		},
		Replayed: nil,
	}
}

// gateObjectScenario returns the scenario of one operation: it saves the object
// at seed with doc, then sends method to target with body.
func gateObjectScenario(seed, doc, method, target, body string) headertest.Scenario {
	return func(t *testing.T) headertest.Probe {
		t.Helper()

		_, h := newGateHandler(t, adminGatesAndInstallation())

		put := serveGate(t, h, gateCall{http.MethodPut, seed, doc, ""})
		wantStatus(t, put, http.StatusOK)

		return headertest.Probe{
			ETag: put.Header().Get("ETag"),
			Send: func(headers map[string]string) headertest.Answer {
				rec := serveGate(t, keyedGate{h: h, key: headers["Idempotency-Key"]},
					gateCall{method, target, body, headers["If-Match"]})

				return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
			},
			Replayed: nil,
		}
	}
}

// createOrReplaceScenario returns the scenario of a PUT that makes an object
// without If-Match and replaces one with it: a request without the header goes
// to created, which does not exist, and any other request goes to seed.
func createOrReplaceScenario(seed, created, doc string) headertest.Scenario {
	replace := gateObjectScenario(seed, doc, http.MethodPut, seed, doc)
	create := gateObjectScenario(seed, doc, http.MethodPut, created, doc)

	return func(t *testing.T) headertest.Probe {
		t.Helper()

		probe, fresh := replace(t), create(t)
		sendReplace := probe.Send

		probe.Send = func(headers map[string]string) headertest.Answer {
			if headers["If-Match"] == "" {
				return fresh.Send(headers)
			}

			return sendReplace(headers)
		}

		return probe
	}
}

// backupScenarios returns the scenarios of the backup and restore write
// operations for the check of the header flags.
func backupScenarios() map[string]headertest.Scenario {
	// send sends one request of a scenario with the extra headers of the
	// check.
	send := func(
		t *testing.T, handler testHandler, method, path, body string, headers map[string]string,
	) headertest.Answer {
		t.Helper()

		var reader io.Reader = http.NoBody

		if body != "" {
			reader = strings.NewReader(body)
		}

		req := httptest.NewRequestWithContext(t.Context(), method, path, reader)
		req.Header.Set("Authorization", "Bearer test-token")

		for name, value := range headers {
			req.Header.Set(name, value)
		}

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
	}

	return map[string]headertest.Scenario{
		"startBackup": func(t *testing.T) headertest.Probe {
			t.Helper()

			fix := quickBackupFixture(t, nil)

			return headertest.Probe{
				ETag: "",
				Send: func(headers map[string]string) headertest.Answer {
					return send(t, fix.handler, http.MethodPost, "/api/dustpan/v1/backups", "", headers)
				},
				Replayed: nil,
			}
		},
		"startRestore": func(t *testing.T) headertest.Probe {
			t.Helper()

			fix := newRestoreFixture(t)

			return headertest.Probe{
				ETag: "",
				Send: func(headers map[string]string) headertest.Answer {
					return send(
						t, fix.handler, http.MethodPost, "/api/dustpan/v1/restores",
						`{"backupID":"bkp-missing000000000001"}`, headers,
					)
				},
				Replayed: nil,
			}
		},
		"cancelRestore": func(t *testing.T) headertest.Probe {
			t.Helper()

			stores := openBackupDeps(t)

			// The backup runs over the plain target, so the gate of the
			// restore target only holds the restore: the start of the
			// restore reads the manifest once, and the restore worker then
			// waits at the gate before its swap.
			plain := newRestoreFixtureOver(t, stores, stores.target)

			backupID := backup.ID("bkp-header0000000000001")
			if _, err := plain.backups.Run(t.Context(), backupID); err != nil {
				t.Fatalf("run backup %s: %v", backupID, err)
			}

			gate := make(chan struct{})

			t.Cleanup(func() { close(gate) })

			fix := newRestoreFixtureOver(t, stores, &gatedRestoreTarget{
				inner: stores.target, gate: gate, reached: nil, reads: atomic.Int32{},
			})

			doc := startRestore(t, fix.handler, `{"backupID":"`+backupID.String()+`"}`)

			return headertest.Probe{
				ETag: "",
				Send: func(headers map[string]string) headertest.Answer {
					return send(t, fix.handler, http.MethodPost, cancelPath(doc.ID), "", headers)
				},
				Replayed: nil,
			}
		},
	}
}
