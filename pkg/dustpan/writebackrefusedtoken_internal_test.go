package dustpan

import (
	"crypto/tls"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// revokeTokens ends each installation token of the fake host. The server still keeps
// them.
func revokeTokens(t *testing.T, w *abandonWorld) {
	t.Helper()

	var tlsConfig tls.Config

	tlsConfig.RootCAs, tlsConfig.MinVersion = w.fake.CertPool(), tls.VersionTLS13

	var transport http.Transport

	transport.TLSClientConfig = &tlsConfig
	defer transport.CloseIdleConnections()

	tokens := w.fake.IssuedTokens()
	if len(tokens) == 0 {
		t.Fatal("the server has no token")
	}

	for _, token := range tokens {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, w.fake.URL()+"/installation/token",
			http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Authorization", "Bearer "+token)

		res, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("revoke a token: %v", err)
		}

		if closeErr := res.Body.Close(); closeErr != nil || res.StatusCode != http.StatusNoContent {
			t.Fatalf("revoke a token = %d, %v", res.StatusCode, closeErr)
		}
	}
}

// TestDeliveryAfterRevokedTokens ends the tokens between the start and the delivery.
// The server gets new ones, and the job has its commit.
func TestDeliveryAfterRevokedTokens(t *testing.T) {
	t.Parallel()

	for _, d := range []job.Delivery{job.DeliveryDirectPush, job.DeliveryReviewRequest} {
		want := waitAnswer{State: string(job.StateAwaitingState), Wait: ""}
		if got := deliverWith(t, d, forge.DefaultCheckLimits().PerApp, revokeTokens); got != want {
			t.Errorf("%s: job = %+v, want %+v", d, got, want)
		}
	}
}

// TestCleanupAfterRevokedTokens ends the tokens between the delivery and the
// cancel. The cleanup gets new ones and deletes the branch.
func TestCleanupAfterRevokedTokens(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, job.DeliveryReviewRequest)
	id := w.start(t, editBody("large", "")).ID
	branch := w.delivered(t, id).Delivery.Branch

	revokeTokens(t, w)
	w.request(t, http.MethodPost, jobsPath+"/"+id+"/cancel", "{}", http.StatusOK)
	w.cleaned(t, job.ID(id), job.CleanupDeleted)

	if _, err := w.fake.Head(abandonRepo, branch); err == nil {
		t.Error("the branch still exists")
	}
}

// TestViewCostOfTheApp counts the signed calls of a read of the edits when the server
// has no token for it.
func TestViewCostOfTheApp(t *testing.T) {
	t.Parallel()

	const start, view = 2, 2

	for calls, want := range map[int]int{
		start + view: http.StatusOK, start + view - 1: http.StatusServiceUnavailable,
	} {
		limits := forge.DefaultCheckLimits()
		limits.PerApp = calls

		w := newEditWorldOf(t, "", func(srv *Server) { srv.writeBackExecutor = nil }, WithGitHostCheckLimits(limits))
		id := w.start(t, editBody("large", "")).ID

		changeAssignments(t, w)
		w.request(t, http.MethodGet, jobsPath+"/"+id+"/edits", "", want)
	}
}
