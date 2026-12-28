package servertest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	issuedReason = "plugin download URL issued"
	movedReason  = "the namespace of the URL was deleted and made again"
)

// TestServer_PluginURLAfterNamespaceRename changes the name of acme to the ID
// of the namespace beta, as an old database can hold it. An address of the
// install routes with that text is beta. The plugin lookup reads a name, so the
// same text is the renamed namespace: the URL opens its archive, and the audit
// entry is in its log with the grant that gives the read there. A URL of the
// old name opens nothing, also after another namespace takes the old name.
func TestServer_PluginURLAfterNamespaceRename(t *testing.T) {
	t.Parallel()

	c := servertest.Start(t, 1)
	archive := publishPlugin(t, c)
	send(t, c, request{
		server: 0, method: http.MethodPost, path: "/api/server/namespaces", body: `{"name":"beta"}`,
		want: http.StatusCreated,
	})

	acme, beta := namespaceOf(t, c, "acme"), namespaceOf(t, c, "beta")
	r := newReader(t, c)
	oldURL := lookupAs(t, c, r.Secret)

	// The lookup takes no ID: an ID that no namespace has as its name is an
	// unknown namespace.
	for _, id := range []namespace.ID{acme.ID, beta.ID} {
		if status, _ := lookupIn(t, c, servertest.Token, id.String()); status != http.StatusNotFound {
			t.Errorf("lookup with the ID %s as the namespace = %d, want 404", id, status)
		}
	}

	renamed := beta.ID.String()
	renameNamespace(t, c, "acme", renamed)

	if status, _ := lookupIn(t, c, servertest.Token, "acme"); status != http.StatusNotFound {
		t.Errorf("lookup with the old name = %d, want 404", status)
	}

	requireDownload(t, oldURL, http.StatusNotFound, archive)

	grant := grantReader(t, c, renamed, r.ID)

	status, newURL := lookupIn(t, c, r.Secret, renamed)
	if status != http.StatusOK {
		t.Fatalf("lookup with the new name = %d, want 200", status)
	}

	requireDownload(t, newURL, http.StatusOK, archive)
	requireIssue(t, entriesWith(t, c, namespace.Name(renamed), issuedReason), r.ID, grant)

	// Another namespace takes the old name. It has another ID.
	next := acme
	next.ID = namespace.NewID()

	if err := c.Store(t, 0).CreateNamespace(t.Context(), next); err != nil {
		t.Fatalf("make a namespace with the old name: %v", err)
	}

	requireDownload(t, oldURL, http.StatusNotFound, archive)

	if n := len(entriesWith(t, c, audit.ServerScope, movedReason)); n != 1 {
		t.Errorf("the installation scope has %d entries for the URL of the old name, want 1", n)
	}

	if n := len(entriesWith(t, c, "beta", issuedReason)); n != 0 {
		t.Errorf("the log of beta has %d entries of an issue, want 0", n)
	}
}

// requireDownload checks the status of a download with url, and that only a
// status of 200 comes with archive.
func requireDownload(t *testing.T, url string, want int, archive []byte) {
	t.Helper()

	if status, got := fetch(t, url); status != want || bytes.Equal(got, archive) != (want == http.StatusOK) {
		t.Errorf("download = %d with %d bytes, want %d", status, len(got), want)
	}
}

// requireIssue checks the one entry of an issue: it names the principal and
// the grant that gives the read in the namespace of the URL.
func requireIssue(t *testing.T, entries []audit.Entry, principalID, grant string) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("the log of the renamed namespace has %d entries of an issue, want 1", len(entries))
	}

	e := entries[0]
	if e.Subject != "ci-reader" {
		t.Errorf("the entry names the subject %q of %s, want ci-reader", e.Subject, principalID)
	}

	if !slices.ContainsFunc(e.Changes, func(ch audit.Change) bool {
		return ch.Key == "registry.readGrants" && ch.New == grant
	}) {
		t.Errorf("the entry does not name the grant %s: %+v", grant, e.Changes)
	}
}

// entriesWith returns the entries of the log of ns with the reason.
func entriesWith(t *testing.T, c *servertest.Cluster, ns namespace.Name, reason string) []audit.Entry {
	t.Helper()

	list, err := c.Store(t, 0).List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("read the log of %s: %v", ns, err)
	}

	return slices.DeleteFunc(list.Entries, func(e audit.Entry) bool { return e.Reason != reason })
}

// namespaceOf returns the record of the namespace name.
func namespaceOf(t *testing.T, c *servertest.Cluster, name namespace.Name) namespace.Namespace {
	t.Helper()

	ns, err := c.Store(t, 0).GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("read the namespace %s: %v", name, err)
	}

	return ns
}

// renameNamespace changes the name in the row of a namespace and keeps its ID.
// The server has no rename.
func renameNamespace(t *testing.T, c *servertest.Cluster, name, newName string) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), c.SchemaURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()

	// The default collection and its placement rule reference the name. The
	// registry reads neither, so they go away.
	for _, stmt := range []string{
		`DELETE FROM placement_rules WHERE namespace = @old`,
		`DELETE FROM collections WHERE namespace = @old`,
		`UPDATE namespaces SET name = @new WHERE name = @old`,
	} {
		if _, err := conn.Exec(t.Context(), stmt, pgx.NamedArgs{"new": newName, "old": name}); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// grantReader gives the principal a role with registry:read in ns and returns
// the ID of the grant.
func grantReader(t *testing.T, c *servertest.Cluster, ns, principalID string) string {
	t.Helper()

	status, answer := c.Do(t, 0, http.MethodPost, "/api/server/namespaces/"+ns+"/grants",
		`{"subject":"principal:`+principalID+`","role":"`+createRole(t, c)+`"}`)

	var grant struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(answer), &grant); err != nil || status != http.StatusCreated || grant.ID == "" {
		t.Fatalf("grant in %s = %d %s, %v", ns, status, answer, err)
	}

	return grant.ID
}

// lookupIn asks for the plugin in the namespace ns with token. It returns the
// status and, for 200, the URL of the archive.
func lookupIn(t *testing.T, c *servertest.Cluster, token, ns string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		c.URL(0)+"/api/registry/packages/private/"+ns+"/payments/versions/latest", http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "token "+token)

	status, body := exchange(t, req)
	if status != http.StatusOK {
		return status, ""
	}

	var pkg struct {
		URL string `json:"pluginDownloadURL"`
	}

	if err := json.Unmarshal(body, &pkg); err != nil {
		t.Fatalf("read the lookup: %v", err)
	}

	return status, pkg.URL + pluginArchive
}
