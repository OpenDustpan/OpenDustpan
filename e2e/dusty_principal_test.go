//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// dustyPerson is the person that connects the model.
type dustyPerson struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Kind    string `json:"kind"`
}

// dustyGrant is one grant on the wire.
type dustyGrant struct {
	ID     string `json:"id"`
	Role   string `json:"role"`
	Object string `json:"object"`
}

// dustyPrincipal is one agent record on the wire.
type dustyPrincipal struct {
	ID       string       `json:"id"`
	Subject  string       `json:"subject"`
	Kind     string       `json:"kind"`
	Sponsors []string     `json:"sponsors"`
	Creator  string       `json:"creator"`
	Grants   []dustyGrant `json:"ceilingGrants"`
}

// dustyAnswer decodes the answer of GET /api/server/principals?kind=agent.
type dustyAnswer struct {
	Principals []dustyPrincipal `json:"principals"`
	NextCursor string           `json:"nextCursor"`
	Total      int64            `json:"total"`
}

// dustyCeiling holds the IDs of the two ceiling grants of the record.
type dustyCeiling struct {
	installation string
	namespace    string
}

// TestDustyPrincipalGuide makes the Dusty principal through the connect use
// case and then runs the commands of the Dusty principal guide against the
// same server. No route connects the model, so the step calls
// agent.ConnectModel through the test server. The read step uses the
// installation route and the bootstrap admin token, as a person does.
func TestDustyPrincipalGuide(t *testing.T) {
	t.Parallel()

	c := servertest.Start(t, 1)
	store := c.Store(t, 0)

	person := makeDustyPerson(t, c)
	makeDustyNamespace(t, c)
	checkDustyAbsent(t, c)
	connectDusty(t, store, person)

	outputs := runDustyPage(t, c.URL(0), servertest.Token)
	got := decodeDustyAnswer(t, outputs[0])

	checkDustyIdentity(t, got, person)

	ceiling := checkDustyGrants(t, got)
	checkDustyGrantLists(t, outputs, ceiling.installation, ceiling.namespace)
}

// makeDustyPerson makes the person that connects the model and returns it.
func makeDustyPerson(t *testing.T, c *servertest.Cluster) dustyPerson {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodPost, "/api/server/principals",
		`{"subject":"dana@example.com","displayName":"Dana","kind":"person"}`)
	if status != http.StatusCreated {
		t.Fatalf("make the sponsor: status %d, body %s", status, body)
	}

	var person dustyPerson
	if err := json.Unmarshal([]byte(body), &person); err != nil {
		t.Fatalf("decode the sponsor: %v, body %s", err, body)
	}

	if person.Kind != "person" || person.ID == "" {
		t.Fatalf("sponsor = %+v, want a person with an ID", person)
	}

	return person
}

// makeDustyNamespace makes the namespace of the ceiling grant.
func makeDustyNamespace(t *testing.T, c *servertest.Cluster) {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`)
	if status != http.StatusCreated {
		t.Fatalf("make the namespace: status %d, body %s", status, body)
	}
}

// checkDustyAbsent proves that no agent record exists before the connect.
func checkDustyAbsent(t *testing.T, c *servertest.Cluster) {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodGet, "/api/server/principals?kind=agent", "")
	if status != http.StatusOK {
		t.Fatalf("list before the connect: status %d, body %s", status, body)
	}

	var before dustyAnswer
	if err := json.Unmarshal([]byte(body), &before); err != nil {
		t.Fatalf("decode the list before the connect: %v, body %s", err, body)
	}

	if before.Total != 0 || len(before.Principals) != 0 {
		t.Fatalf("the list before the connect holds %d agents, want none", before.Total)
	}
}

// connectDusty connects the model for person, and connects it again to
// prove that the second call exits before the write.
func connectDusty(t *testing.T, store *postgres.Store, person dustyPerson) {
	t.Helper()

	authorizer, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:         nil,
		Store:       store,
		Callers:     store,
		Collections: nil,
		Units:       nil,
		Principals:  store,
	})
	if err != nil {
		t.Fatalf("make the authorizer: %v", err)
	}

	// The grant check of the connect write is the one of the access
	// service, as in production: it refuses a protected role for the agent
	// in the transaction of the write.
	grants, err := access.NewService(access.ServiceConfig{
		Store:      store,
		Directory:  store,
		Namespaces: store,
		Authorizer: authorizer,
		Reach: access.ReachConfig{
			Grants: store, Roles: store, Callers: store, Principals: store, Collections: nil, Units: store,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: nil, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("make the access service: %v", err)
	}

	service, err := agent.NewService(agent.Config{
		Store:      store,
		Audit:      store,
		Principals: store,
		Namespaces: store,
		Authorizer: authorizer,
		Grants:     grants,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("make the agent service: %v", err)
	}

	actor := identity.Principal{
		Subject:                person.Subject,
		DisplayName:            "",
		Admin:                  true,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindPerson,
		Credential:             "",
		JobID:                  "",
	}
	input := agent.ConnectInput{Namespaces: []namespace.Name{"acme"}}

	if err := service.ConnectModel(t.Context(), actor, input); err != nil {
		t.Fatalf("connect the model: %v", err)
	}

	if err := service.ConnectModel(t.Context(), actor, input); err != nil {
		t.Fatalf("connect the model a second time: %v", err)
	}
}

// decodeDustyAnswer reads the first block of the guide: one agent record.
func decodeDustyAnswer(t *testing.T, output string) dustyPrincipal {
	t.Helper()

	var answer dustyAnswer
	if err := json.Unmarshal([]byte(output), &answer); err != nil {
		t.Fatalf("decode the guide answer: %v, output %s", err, output)
	}

	if answer.Total != 1 || len(answer.Principals) != 1 {
		t.Fatalf("the guide lists %d agents, want 1", answer.Total)
	}

	return answer.Principals[0]
}

// checkDustyIdentity checks the subject, the creator and the sponsors of the
// record that the guide shows.
func checkDustyIdentity(t *testing.T, got dustyPrincipal, person dustyPerson) {
	t.Helper()

	if got.Subject != "dusty" || got.Kind != "agent" {
		t.Fatalf("agent = %+v, want subject dusty and kind agent", got)
	}

	if len(got.Sponsors) != 1 || got.Sponsors[0] != person.ID {
		t.Fatalf("sponsors = %v, want the connecting person %s", got.Sponsors, person.ID)
	}

	if got.Creator != person.ID {
		t.Fatalf("creator = %s, want the connecting person %s", got.Creator, person.ID)
	}
}

// checkDustyGrants checks the two ceiling grants of the record: the read
// role on the installation and the tool role on acme.
func checkDustyGrants(t *testing.T, got dustyPrincipal) dustyCeiling {
	t.Helper()

	if len(got.Grants) != 2 {
		t.Fatalf("ceiling grants = %+v, want 2", got.Grants)
	}

	var ceiling dustyCeiling

	for _, g := range got.Grants {
		switch {
		case g.Object == "@server" && g.Role == "agent-tools-read":
			ceiling.installation = g.ID
		case g.Object == "acme" && g.Role == "agent-tools":
			ceiling.namespace = g.ID
		default:
			t.Fatalf("ceiling grant = %+v, want agent-tools-read on @server or agent-tools on acme", g)
		}
	}

	if ceiling.installation == "" {
		t.Fatalf("ceiling grants = %+v, want agent-tools-read on @server", got.Grants)
	}

	if ceiling.namespace == "" {
		t.Fatalf("ceiling grants = %+v, want agent-tools on acme", got.Grants)
	}

	return ceiling
}

// checkDustyGrantLists proves that the grant lists of the guide show the
// same grants as the record.
func checkDustyGrantLists(t *testing.T, outputs []string, installation, namespaceGrant string) {
	t.Helper()

	if !strings.Contains(outputs[2], installation) {
		t.Fatalf("the installation grant list has no %s:\n%s", installation, outputs[2])
	}

	if !strings.Contains(outputs[3], namespaceGrant) {
		t.Fatalf("the namespace grant list has no %s:\n%s", namespaceGrant, outputs[3])
	}
}

// runDustyPage runs each sh block of the Dusty principal guide as written,
// with the variables that the guide names, and returns the output of each
// block in page order.
func runDustyPage(t *testing.T, baseURL, token string) []string {
	t.Helper()

	page := "docs/guides/dusty-principal.md"

	root, err := os.OpenRoot(repoRoot(t))
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	defer func() {
		closeErr := root.Close()
		if closeErr != nil {
			t.Errorf("close the repository: %v", closeErr)
		}
	}()

	data, err := root.ReadFile(page)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	blocks := shellBlocks(string(data))
	if len(blocks) == 0 {
		t.Fatalf("the guide has no sh block: %s", page)
	}

	outputs := make([]string, 0, len(blocks))
	for i, block := range blocks {
		out := runDustyBlock(t, i, block, baseURL, token)
		outputs = append(outputs, out)
	}

	return outputs
}

// runDustyBlock runs one block of the guide in a fresh directory, with the
// closed environment that the guide names, and returns its output.
func runDustyBlock(t *testing.T, i int, block, baseURL, token string) string {
	t.Helper()

	dir := t.TempDir()

	cmd := exec.CommandContext(t.Context(), "bash")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(block + "\n")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"TMPDIR=" + dir,
		"OPENDUSTPAN_URL=" + baseURL,
		"TOKEN=" + token,
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the guide block %d failed: %v\ncommand:\n%s\noutput:\n%s", i+1, err, block, out)
	}

	return string(out)
}

// shellBlocks returns the text of each sh block of a Markdown page, in
// order.
func shellBlocks(page string) []string {
	var blocks []string

	var cur []string

	open := false
	for line := range strings.SplitSeq(page, "\n") {
		if !open {
			open = line == "```sh"
			continue
		}

		if line == "```" {
			blocks = append(blocks, strings.Join(cur, "\n"))
			cur = nil
			open = false
			continue
		}

		cur = append(cur, line)
	}

	return blocks
}
