package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/perf/compare"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

const (
	// githubURL is the only address that gets the token. No flag and no variable
	// changes it.
	githubURL = "https://api.github.com"

	// issuesPerPage keeps a page of long issues below the size limit of an answer.
	issuesPerPage = 25
	// maxPages is the largest number of pages that Find reads. The last one must
	// be empty.
	maxPages = 20
	// maxQuoted is the largest part of an error text that can come from an answer,
	// in characters before the escapes. It has space for the URL of a request.
	maxQuoted = 600
)

var (
	errToken      = errors.New("set GITHUB_TOKEN to a GitHub token")
	errRepository = errors.New("set GITHUB_REPOSITORY to the owner and the name of the repository, as owner/name")
	errAttempt    = errors.New(
		"GITHUB_RUN_ATTEMPT is not 1, and a repeated run changes no issue: start a new run with: gh workflow run nightly-perf.yml",
	)
	errStatus = errors.New("unexpected status")
	errNoList = errors.New("the answer is not a list of issues")
	errEntry  = errors.New(
		"an entry of the issue list has no positive number, title, author or open state, so an issue may be missing",
	)
	errNumber = errors.New("the number of an issue must be more than 0")
	errPages  = errors.New("the repository has more issue pages than the limit, so an issue may be missing")
)

var (
	tokenRE = regexp.MustCompile(`^[A-Za-z0-9._=-]{1,1000}$`)
	// The name of a repository is never "." or "..", which would change the path.
	repositoryRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/(\.{0,2}[A-Za-z0-9_-][A-Za-z0-9._-]{0,97})$`)
)

// github is the issue tracker port on the REST API of GitHub.
type github struct {
	client *http.Client
	// issues is the URL of the issues of the repository.
	issues string
	token  string
	// open and failed hold the result of the first read of the list. The job looks
	// for each title one time, so an issue that it opens or closes changes no
	// answer. A failed read stays failed, so that a slow server gets one read and
	// not one for each measurement.
	open   []compare.Issue
	failed error
	read   bool
}

// entry is one entry of the issue list.
type entry struct {
	compare.Issue

	State string `json:"state"`
	// isPull is true for a pull request. This route returns pull requests too.
	isPull bool
}

func (e entry) complete() bool {
	return e.Number > 0 && e.Title != "" && e.Author.Login != "" && e.Author.Type != "" && e.State == "open"
}

// answerError is an error whose text can hold a part of an answer. Its text is
// safe for a log. It has no Unwrap method, because the text of the cause can
// hold the token.
type answerError struct {
	text  string
	cause error
}

func (e *answerError) Error() string { return e.text }

// Is reports whether the cause is target.
func (e *answerError) Is(target error) bool { return errors.Is(e.cause, target) }

// githubFromEnvironment makes the client of the binary. It accepts public
// addresses and the certificate authorities of the system only.
//
// A repeated run would change the issues from the figures of an old night, so
// only the first attempt of a workflow run gets a client.
func githubFromEnvironment() (*github, error) {
	if os.Getenv("GITHUB_RUN_ATTEMPT") != "1" {
		return nil, errAttempt
	}

	return newGitHub(
		httpClient(egress.Rules{Allow: nil, LoopbackForTests: false}, nil),
		githubURL,
		os.Getenv("GITHUB_REPOSITORY"),
		os.Getenv("GITHUB_TOKEN"),
	)
}

// httpClient applies the egress rules of the server: https only, no redirect, a
// time limit for each request and no proxy from the environment.
func httpClient(rules egress.Rules, roots *x509.CertPool) *http.Client {
	return egresshttp.ClientWith(rules, egress.NoRedirect, egress.HTTPSOnly,
		egresshttp.Options{TLS: tlspolicy.Policy{}, RootCAs: roots, Resolver: nil})
}

// newGitHub checks the repository and the token before any request. An error
// never holds their values.
func newGitHub(client *http.Client, baseURL, repository, token string) (*github, error) {
	if !tokenRE.MatchString(token) {
		return nil, errToken
	}

	if !repositoryRE.MatchString(repository) {
		return nil, errRepository
	}

	return &github{
		client: client,
		issues: baseURL + "/repos/" + repository + "/issues",
		token:  token,
		open:   nil,
		failed: nil,
		read:   false,
	}, nil
}

// Find returns the open issues of the workflow token with this title. It reads
// the list one time, page by page, until a page is empty.
func (g *github) Find(ctx context.Context, title string) ([]compare.Issue, error) {
	if !g.read {
		g.open, g.failed = g.list(ctx)
		g.read = true
	}

	if g.failed != nil {
		return nil, g.failed
	}

	var found []compare.Issue

	for _, issue := range g.open {
		if issue.Title == title {
			found = append(found, issue)
		}
	}

	return found, nil
}

func (g *github) Open(ctx context.Context, title, body string) error {
	return g.send(ctx, http.MethodPost, "", map[string]string{"title": title, "body": body}, http.StatusCreated)
}

func (g *github) Comment(ctx context.Context, number int, body string) error {
	path, err := issuePath(number)
	if err != nil {
		return err
	}

	return g.send(ctx, http.MethodPost, path+"/comments", map[string]string{"body": body}, http.StatusCreated)
}

// Close closes the issue before it adds the comment. The other order would add
// one more comment each night while the close fails.
func (g *github) Close(ctx context.Context, number int, body string) error {
	path, err := issuePath(number)
	if err != nil {
		return err
	}

	if err := g.send(ctx, http.MethodPatch, path, map[string]string{"state": "closed"}, http.StatusOK); err != nil {
		return err
	}

	return g.Comment(ctx, number, body)
}

// issuePath gives the path of one issue after the issues of the repository.
//
// Defense in depth: list refuses a number below 1 too. This check stays so that
// a new caller of Comment or Close cannot send a request to a different path.
func issuePath(number int) (string, error) {
	if number < 1 {
		return "", fmt.Errorf("%w: %d", errNumber, number)
	}

	return "/" + strconv.Itoa(number), nil
}

// list reads the oldest issue first, so that an issue that someone opens during
// the read goes to the end and moves no other issue to a different page.
func (g *github) list(ctx context.Context) ([]compare.Issue, error) {
	var open []compare.Issue

	for page := range maxPages {
		query := url.Values{
			"creator": {compare.IssueAuthor}, "state": {"open"}, "sort": {"created"}, "direction": {"asc"},
			"per_page": {strconv.Itoa(issuesPerPage)}, "page": {strconv.Itoa(page + 1)},
		}

		answer, err := g.call(ctx, http.MethodGet, "?"+query.Encode(), nil, http.StatusOK)
		if err != nil {
			return nil, err
		}

		issues, err := g.decode(answer)
		if err != nil {
			return nil, err
		}

		if len(issues) == 0 {
			return open, nil
		}

		for _, issue := range issues {
			if !issue.isPull {
				open = append(open, issue.Issue)
			}
		}
	}

	return nil, errPages
}

// decode reads one page of the list. An incomplete entry is an error, because
// it can be an issue that the job then opens again.
func (g *github) decode(answer []byte) ([]entry, error) {
	var (
		issues []entry
		fields []map[string]json.RawMessage
	)
	if err := errors.Join(json.Unmarshal(answer, &issues), json.Unmarshal(answer, &fields)); err != nil {
		return nil, g.safe("decode issues", err)
	}

	// A null answer is not an empty page.
	if issues == nil {
		return nil, errNoList
	}

	for i := range issues {
		if !issues[i].complete() {
			return nil, errEntry
		}
	}

	// Both lists come from the same answer, so they have the same length.
	for i, keys := range fields {
		// Only a pull request has this key.
		_, issues[i].isPull = keys["pull_request"]
	}

	return issues, nil
}

// send sends fields as a JSON object.
func (g *github) send(ctx context.Context, method, path string, fields map[string]string, want int) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}

	_, err = g.call(ctx, method, path, body, want)

	return err
}

// call sends one request and returns the body of an answer with the status want.
// Each error leaves through safe.
func (g *github) call(ctx context.Context, method, path string, body []byte, want int) ([]byte, error) {
	answer, err := g.exchange(ctx, method, path, body, want)
	if err != nil {
		return nil, g.safe(method+" issues"+path, err)
	}

	return answer, nil
}

// safe removes the token from the text of err before it cuts the text, so that
// no part of the token stays. The quotes keep a line of the answer from being
// read as a line of the log.
func (g *github) safe(action string, err error) error {
	text := strings.ReplaceAll(err.Error(), g.token, "[token]")

	return &answerError{text: fmt.Sprintf("%s: %.*q", action, maxQuoted, text), cause: err}
}

// exchange does the work of call. The text of its errors is not safe for a log.
func (g *github) exchange(ctx context.Context, method, path string, body []byte, want int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, g.issues+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("make request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "opendustpan-perfcompare")
	req.Header.Set("X-Github-Api-Version", "2022-11-28")

	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call GitHub: %w", err)
	}

	answer, err := egresshttp.ReadBody(resp)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}

	if resp.StatusCode != want {
		return nil, fmt.Errorf("%w %d: %s", errStatus, resp.StatusCode, answer)
	}

	return answer, nil
}
