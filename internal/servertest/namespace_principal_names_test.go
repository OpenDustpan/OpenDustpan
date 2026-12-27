package servertest_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// namedBot is a service principal of a namespace with one stored token.
type namedBot struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Name    string `json:"name"`
	secret  string
}

// botName is the short name of each service principal of these tests.
const botName = "ci-deploy"

// newNamedBot creates the service principal botName in ns with a token, as the
// administrator.
func newNamedBot(h *rtHarness, ns namespace.Name) namedBot {
	h.t.Helper()
	h.token = ""

	var bot namedBot
	h.decode(h.call(http.MethodPost, "/api/server/namespaces/"+ns.String()+"/principals",
		`{"subject":"`+botName+`"}`, http.StatusCreated), &bot)

	var token struct {
		Secret string `json:"secret"`
	}
	h.decode(h.call(http.MethodPost, "/api/server/principals/"+bot.ID+"/tokens",
		`{"name":"ci"}`, http.StatusCreated), &token)

	bot.secret = token.Secret

	return bot
}

// grantAdmin gives bot the role admin on ns, as the administrator.
func grantAdmin(h *rtHarness, ns namespace.Name, bot namedBot) {
	h.t.Helper()
	h.token = ""
	h.call(http.MethodPost, "/api/server/namespaces/"+ns.String()+"/grants",
		`{"subject":"principal:`+bot.ID+`","role":"admin"}`, http.StatusCreated)
}

// TestNamespacePrincipalsWithOneNameStayApart runs three service principals
// with the name ci-deploy through the HTTP API: one in acme, one in beta, and
// one in acme that is made after the delete of the first one. No grant, token,
// approval or lock of one applies to another one.
func TestNamespacePrincipalsWithOneNameStayApart(t *testing.T) {
	t.Parallel()

	const (
		readACME = "/api/server/namespaces/acme/principals"
		approve  = `{"verdict":"approve"}`
	)

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")
	h.call(http.MethodPost, "/api/server/namespaces", `{"name":"beta"}`, http.StatusCreated)
	h.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/approval-default", `{"count":3}`, http.StatusOK)

	job := waitingRefresh(h)
	lock := "/api/inventory/unit-lock?unit=" + url.QueryEscape("opentofu:acme/web")

	first, other := newNamedBot(h, "acme"), newNamedBot(h, "beta")
	grantAdmin(h, "acme", first)
	grantAdmin(h, "beta", other)

	if first.Name != botName || other.Name != botName || first.Subject == other.Subject {
		t.Fatalf("principals = %q, %q and %q, %q, want one name and two subjects",
			first.Name, first.Subject, other.Name, other.Subject)
	}

	// The grant of the first one gives nothing to the one of beta.
	h.token = other.secret
	h.call(http.MethodGet, readACME, "", http.StatusForbidden)
	h.call(http.MethodDelete, lock, "", http.StatusForbidden)

	h.token = first.secret
	h.call(http.MethodGet, readACME, "", http.StatusOK)
	h.call(http.MethodPost, job+"/approvals", approve, http.StatusCreated)
	h.call(http.MethodPost, job+"/approvals", approve, http.StatusConflict)
	h.call(http.MethodPut, lock, `{"reason":"release"}`, http.StatusOK)

	h.token = ""
	h.call(http.MethodDelete, readACME+"/"+first.ID, "", http.StatusNoContent)

	again := newNamedBot(h, "acme")

	h.token = first.secret
	h.call(http.MethodGet, readACME, "", http.StatusUnauthorized)

	// The new one has the name, and none of the grants of the first one.
	h.token = again.secret
	h.call(http.MethodGet, readACME, "", http.StatusForbidden)

	grantAdmin(h, "acme", again)

	// With its own grant, it is still not the approver and not the lock holder.
	h.token = again.secret
	h.call(http.MethodDelete, lock, "", http.StatusConflict)

	answer := h.call(http.MethodPost, job+"/approvals", approve, http.StatusCreated)
	if !strings.Contains(answer, first.Subject) || !strings.Contains(answer, again.Subject) {
		t.Errorf("approvals = %s, want one of %s and one of %s", answer, first.Subject, again.Subject)
	}

	checkAuditNames(h, name, first.Subject, again.Subject)
}

// namedAuditEntry is the subject of an audit entry with its name.
type namedAuditEntry struct {
	Subject   string `json:"subject"`
	Name      string `json:"subjectName"`
	Namespace string `json:"subjectNamespace"`
}

// checkAuditNames fails unless the audit log of acme holds an entry of each
// subject, and each one has the name and the namespace of its principal.
func checkAuditNames(h *rtHarness, name string, subjects ...string) {
	h.t.Helper()
	h.token = ""

	var list struct {
		Entries []namedAuditEntry `json:"entries"`
	}
	h.decode(h.call(http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK), &list)

	for _, subject := range subjects {
		found := 0

		for _, e := range list.Entries {
			if e.Subject != subject {
				continue
			}

			found++

			if e.Name != name || e.Namespace != "acme" {
				h.t.Errorf("entry of %s = %q of %q, want %q of acme", subject, e.Name, e.Namespace, name)
			}
		}

		if found == 0 {
			h.t.Errorf("no audit entry of %s", subject)
		}
	}
}

// TestRemadeNamespacePrincipalGetsNoStoredAnswer deletes a service principal
// and makes it again with the same name. The new one sends the request of the
// old one again, with the same idempotency key. The server runs it as a new
// request. A stored answer of the old one leaves the count of the administrator.
func TestRemadeNamespacePrincipalGetsNoStoredAnswer(t *testing.T) {
	t.Parallel()

	const (
		item = "/api/dustpan/v1/namespaces/acme/approval-default"
		key  = "remade-1"
	)

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))

	put := func(bot namedBot) {
		t.Helper()

		status, answer := h.sendWithKey(http.MethodPut, h.cluster.URL(0)+item, "Bearer "+bot.secret, `{"count":2}`, key)
		if status != http.StatusOK {
			t.Fatalf("PUT as %s = %d, want 200: %s", bot.Subject, status, answer)
		}
	}
	wantCount := func(when string, want int) {
		t.Helper()

		h.token = ""

		var got struct {
			Count int `json:"count"`
		}
		h.decode(h.call(http.MethodGet, item, "", http.StatusOK), &got)

		if got.Count != want {
			t.Fatalf("count %s = %d, want %d", when, got.Count, want)
		}
	}

	first := newNamedBot(h, "acme")
	grantAdmin(h, "acme", first)
	put(first)
	wantCount("after the first request", 2)

	h.call(http.MethodPut, item, `{"count":5}`, http.StatusOK)

	// The old one gets its stored answer, so its request changes nothing.
	put(first)
	wantCount("after the repeat of the old one", 5)

	h.call(http.MethodDelete, "/api/server/namespaces/acme/principals/"+first.ID, "", http.StatusNoContent)

	again := newNamedBot(h, "acme")
	grantAdmin(h, "acme", again)
	put(again)
	wantCount("after the request of the new one", 2)
}
