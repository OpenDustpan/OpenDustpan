package githubfake

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The error types of a GraphQL answer.
const (
	gqlStale     = "STALE_DATA"
	gqlForbidden = "FORBIDDEN"
	gqlNotFound  = "NOT_FOUND"
	gqlBadInput  = "UNPROCESSABLE"
)

// gqlRequest is the body of a GraphQL call.
type gqlRequest struct {
	Query     string       `json:"query"`
	Variables gqlVariables `json:"variables"`
}

// gqlVariables holds the input of the mutation, which each mutation decodes.
type gqlVariables struct {
	Input json.RawMessage `json:"input"`
}

type refUpdate struct {
	Name      string `json:"name"`
	BeforeOid string `json:"beforeOid"`
	AfterOid  string `json:"afterOid"`
}

// zeroOid is the value of afterOid that deletes a ref.
const zeroOid = "0000000000000000000000000000000000000000"

// commitInput is the input of the mutation createCommitOnBranch.
type commitInput struct {
	Branch          commitBranch  `json:"branch"`
	Message         commitMessage `json:"message"`
	FileChanges     fileChanges   `json:"fileChanges"`
	ExpectedHeadOid string        `json:"expectedHeadOid"`
}

type commitBranch struct {
	Repository string `json:"repositoryNameWithOwner"`
	Name       string `json:"branchName"`
}

type commitMessage struct {
	Headline string `json:"headline"`
	Body     string `json:"body"`
}

type fileChanges struct {
	Additions []fileAddition `json:"additions"`
	Deletions []fileDeletion `json:"deletions"`
}

type fileAddition struct {
	Path     string `json:"path"`
	Contents string `json:"contents"`
}

type fileDeletion struct {
	Path string `json:"path"`
}

// gqlError answers an error of a GraphQL call. GitHub answers 200 for these.
func (f *Fake) gqlError(w http.ResponseWriter, kind, text string) {
	f.writeJSON(w, http.StatusOK, wireGQLResponse{
		Data:   &wireGQLData{CreateCommitOnBranch: nil, UpdateRefs: nil},
		Errors: []wireGQLError{{Type: kind, Message: text}},
	})
}

// graphql serves the mutations createCommitOnBranch and updateRefs.
func (f *Fake) graphql(w http.ResponseWriter, r *http.Request) {
	if !f.authorize(w, r, BearerInstallation, BearerUser) {
		return
	}

	var req gqlRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.message(w, http.StatusBadRequest, "Problems parsing JSON")

		return
	}

	switch {
	case strings.Contains(req.Query, "createCommitOnBranch") && f.faults.busyCommits > 0:
		f.faults.busyCommits--
		w.WriteHeader(http.StatusServiceUnavailable)
	case strings.Contains(req.Query, "createCommitOnBranch"):
		f.createCommit(w, r, req.Variables.Input)
	case strings.Contains(req.Query, "updateRefs"):
		f.updateRefs(w, r, req.Variables.Input)
	default:
		f.writeJSON(w, http.StatusOK, wireGQLResponse{
			Data: nil,
			Errors: []wireGQLError{
				{Type: gqlBadInput, Message: "the fake GitHub host serves only createCommitOnBranch and updateRefs"},
			},
		})
	}
}

// updateRefs deletes the branches of the input, as GitHub does for an afterOid
// of zeros. It changes nothing when one branch does not have its beforeOid at the
// head. The fake serves only deletes.
func (f *Fake) updateRefs(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	var (
		in      map[string]json.RawMessage
		repoID  string
		updates []refUpdate
	)

	if json.Unmarshal(raw, &in) != nil || json.Unmarshal(in["repositoryId"], &repoID) != nil ||
		json.Unmarshal(in["refUpdates"], &updates) != nil {
		f.gqlError(w, gqlBadInput, "the input does not parse")

		return
	}

	rp := f.repoByNodeID(repoID)
	if rp == nil || !f.permitted(r, rp.name, "metadata", levelNameRead) {
		f.gqlError(w, gqlNotFound, "Could not resolve to a node with the global id of '"+repoID+"'.")

		return
	}

	if !f.permitted(r, rp.name, "contents", levelNameWrite) {
		f.gqlError(w, gqlForbidden, "Resource not accessible by integration")

		return
	}

	for _, u := range updates {
		if refusal := rp.refuseDelete(u); refusal != nil {
			f.gqlError(w, refusal.Type, refusal.Message)

			return
		}
	}

	for _, u := range updates {
		name := strings.TrimPrefix(u.Name, refPrefix)
		f.closePullsOf(rp, name)
		delete(rp.branches, name)
	}

	f.writeJSON(w, http.StatusOK, wireGQLResponse{
		Data:   &wireGQLData{CreateCommitOnBranch: nil, UpdateRefs: &wireGQLRefs{}},
		Errors: nil,
	})
}

// refuseDelete returns the error for the update u, or nil when the fake can delete
// the branch.
func (r *repo) refuseDelete(u refUpdate) *wireGQLError {
	name, isBranch := strings.CutPrefix(u.Name, refPrefix)
	head, found := r.branches[name]

	switch {
	case u.AfterOid != zeroOid:
		return &wireGQLError{Type: gqlBadInput, Message: "the fake GitHub host only deletes refs"}
	case !isBranch || !found || u.BeforeOid != head:
		return &wireGQLError{Type: gqlBadInput, Message: "the ref " + u.Name + " does not point to the expected object"}
	case r.protected[name]:
		return &wireGQLError{Type: gqlForbidden, Message: "Cannot delete this protected branch"}
	default:
		return nil
	}
}

// repoByNodeID returns the repository with the ID id in the GraphQL API, or nil.
func (f *Fake) repoByNodeID(id string) *repo {
	for _, rp := range f.repos {
		if nodeID(rp) == id {
			return rp
		}
	}

	return nil
}

// nodeID returns the ID of rp in the GraphQL API.
func nodeID(rp *repo) string { return fmt.Sprintf("R_fake%d", rp.id) }

// createCommit makes one commit on an existing branch and fails when the head of
// the branch is not expectedHeadOid. A branch with protection refuses the
// commit.
func (f *Fake) createCommit(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	var in commitInput
	if err := json.Unmarshal(raw, &in); err != nil {
		f.gqlError(w, gqlBadInput, "the input does not parse")

		return
	}

	rp, found := f.repos[in.Branch.Repository]
	if !found || !f.permitted(r, in.Branch.Repository, "metadata", levelNameRead) {
		f.gqlError(w, gqlNotFound, "Could not resolve to a Repository with the name '"+in.Branch.Repository+"'.")

		return
	}

	if !f.permitted(r, in.Branch.Repository, "contents", levelNameWrite) {
		f.gqlError(w, gqlForbidden, "Resource not accessible by integration")

		return
	}

	// GitHub names the account of the credential as the author, GitHub itself
	// as the committer, and signs the commit.
	author := f.UserLogin()
	if f.classify(r) == BearerInstallation {
		author = f.AppLogin()
	}

	f.commitOnBranch(w, rp, in, Signature{Author: author, Committer: WebFlow, Verified: true})
}

func (f *Fake) commitOnBranch(w http.ResponseWriter, rp *repo, in commitInput, sig Signature) {
	head, found := rp.branches[in.Branch.Name]

	switch {
	case !found:
		f.gqlError(w, gqlNotFound, "No such branch: "+in.Branch.Name)

		return
	case rp.protected[in.Branch.Name]:
		f.gqlError(w, gqlForbidden, "Repository rule violations found: protected branch "+in.Branch.Name)

		return
	case head != in.ExpectedHeadOid:
		f.gqlError(
			w,
			gqlStale,
			"Expected branch to point to \""+in.ExpectedHeadOid+"\" but it did not. Pull and try again.",
		)

		return
	}

	tip := rp.commits[head]
	if tip == nil {
		f.gqlError(w, gqlNotFound, "No such commit: "+head)

		return
	}

	// GitHub refuses the delete of a file that the branch does not have.
	for _, d := range in.FileChanges.Deletions {
		if _, has := tip.tree[d.Path]; !has {
			f.gqlError(w, gqlBadInput, "the file "+d.Path+" is not in the branch")

			return
		}
	}

	files := map[string][]byte{}

	for _, a := range in.FileChanges.Additions {
		content, err := base64.StdEncoding.DecodeString(a.Contents)
		if err != nil {
			f.gqlError(w, gqlBadInput, "the contents of "+a.Path+" are not base64")

			return
		}

		files[a.Path] = content
	}

	for _, d := range in.FileChanges.Deletions {
		files[d.Path] = nil
	}

	message := in.Message.Headline
	if in.Message.Body != "" {
		message += "\n\n" + in.Message.Body
	}

	c := rp.commitChange(head, change{files: files, entries: nil}, message, f.now(), sig)
	rp.branches[in.Branch.Name] = c.meta.ID

	f.writeJSON(w, http.StatusOK, wireGQLResponse{
		Data: &wireGQLData{CreateCommitOnBranch: &wireGQLPayload{Commit: wireGQLCommit{
			OID: c.meta.ID, CommittedDate: c.meta.Time.UTC().Format("2006-01-02T15:04:05Z"),
		}}, UpdateRefs: nil},
		Errors: nil,
	})
}
