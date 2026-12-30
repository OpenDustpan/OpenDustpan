package holdcaller_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/holdcaller"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestConsoleDeclarationCannotGrantAuthority(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	req.Header.Set("Dustpan-Channel", "console")
	var p identity.Principal
	p.Kind, p.Subject, p.Credential = identity.KindPerson, "tester", identity.CredentialSession
	var by audit.Entry
	by.Channel = audit.ChannelConsole
	if !holdcaller.Person(req, p, &by) {
		t.Fatal("refused person with session")
	}
	by.Channel = audit.ChannelMCP
	if holdcaller.Person(req, p, &by) {
		t.Fatal("ignored trusted agent channel")
	}
	by.Channel = audit.ChannelConsole
	p.Kind = identity.KindService
	if holdcaller.Person(req, p, &by) {
		t.Fatal("accepted service principal")
	}
	p.Kind, p.Credential = identity.KindPerson, identity.CredentialTrustToken
	if holdcaller.Person(req, p, &by) {
		t.Fatal("accepted trust token")
	}
	p.Credential, p.JobID = identity.CredentialAccessToken, "job-a"
	if holdcaller.Person(req, p, &by) {
		t.Fatal("ignored job ID")
	}
}
