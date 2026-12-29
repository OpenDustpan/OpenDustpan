package gitfetch_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/gitwire"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// rebindName is a host name of a test of the dial guard. The resolver of the
// test gives its address.
const rebindName = "rebind.example.com"

// refusedAnswers returns the DNS answers that the outbound address rules
// refuse: each address class that is not a public address.
func refusedAnswers() [][]string {
	return [][]string{
		{"127.0.0.1"},
		{"127.8.9.10"},
		{"10.0.0.5"},
		{"172.16.0.1"},
		{"192.168.1.1"},
		{"169.254.169.254"},
		{"169.254.1.1"},
		{"100.64.0.1"},
		{"0.0.0.0"},
		{"240.0.0.1"},
		{"168.63.129.16"},
		{"::1"},
		{"fe80::1"},
		{"fc00::1"},
		{"fd00:ec2::254"},
		{"::ffff:10.0.0.5"},
		{"::ffff:127.0.0.1"},
		{"::ffff:169.254.169.254"},
		{"64:ff9b::a00:5"},
		{"10.0.0.5", "127.0.0.1", "169.254.169.254"},
	}
}

// TestFetchRefusesAResolvedAddress checks the outbound address rules at the
// dial: the name of the repository is a name that the rules take, and it
// resolves to an address that they refuse. The fetch opens no connection,
// answers the one error of a failed connection, and writes a denial entry.
// Each answer runs for a repository of the connection, with the token, and
// for an address that is not the git address, with no token.
func TestFetchRefusesAResolvedAddress(t *testing.T) {
	t.Parallel()

	for _, answers := range refusedAnswers() {
		for _, form := range []repositoryForm{asPath, asAddress} {
			t.Run(strings.Join(answers, ",")+" for "+string(form), func(t *testing.T) {
				t.Parallel()

				refusesResolved(t, answers, form)
			})
		}
	}
}

func refusesResolved(t *testing.T, answers []string, form repositoryForm) {
	t.Helper()

	if !hasIPv6(t, answers) {
		t.Skip("the machine has no IPv6: the socket fails before the dial guard runs")
	}

	h, accepts, res := fetchResolved(t, strict(answers...), form)
	wantConnectionError(t, h, res)
	h.wantDenials(t, gitfetch.ReasonAddressRefused)

	if n := accepts(); n != 0 {
		t.Errorf("the listener accepted %d connections, want 0", n)
	}

	for _, a := range answers {
		wantNoText(t, h, res.err, a)
	}
}

// repositoryForm is the form of the repository of a request: its path, for
// a repository of the connection, or an https address.
type repositoryForm string

const (
	asPath    repositoryForm = "the path of a repository"
	asAddress repositoryForm = "an address"
)

// fetchResolved runs one fetch from a host name that the resolver of s
// answers, to the port of a listener on loopback that counts its
// connections. It returns the count.
func fetchResolved(t *testing.T, s setup, form repositoryForm) (*harness, func() int64, result) {
	t.Helper()

	port, accepts := countingListener(t)
	address := "https://" + rebindName + ":" + port
	h := newHarness(t, s)
	repository := testRepository

	if form == asAddress {
		repository = address + "/acme/infra.git"
		address = "https://git.example.com"
	}

	h.forge.set(func(f *fakeForge) { f.base = address })

	res := h.fetch(t.Context(), request(repository, scriptedCommit()))

	return h, accepts.Load, res
}

// wantConnectionError fails the test when the error of res is not exactly
// gitfetch.ErrConnection: an error that can pass, with a text that does not
// tell a refused address from a name that does not resolve.
func wantConnectionError(t *testing.T, h *harness, res result) {
	t.Helper()

	h.wantClass(t, res, classRetry)

	if !errors.Is(res.err, gitfetch.ErrConnection) {
		t.Fatalf("Fetch = %v, want gitfetch.ErrConnection", res.err)
	}

	if errors.Is(res.err, egress.ErrRefused) {
		t.Errorf("Fetch = %v: the error tells the caller that a rule refused the address", res.err)
	}

	for _, text := range []string{res.err.Error(), fmt.Sprintf("%+v", res.err)} {
		if text != gitfetch.ErrConnection.Error() {
			t.Errorf("the text of the error is %q, want exactly %q", text, gitfetch.ErrConnection.Error())
		}

		for _, word := range []string{"rules", "refused", "allowed", "public", "reserved", rebindName} {
			if strings.Contains(text, word) {
				t.Errorf("the text of the error %q holds %q", text, word)
			}
		}
	}
}

// wantNoText fails the test when the error or an audit entry holds text.
func wantNoText(t *testing.T, h *harness, err error, text string) {
	t.Helper()

	if err != nil && strings.Contains(fmt.Sprintf("%v %+v", err, err), text) {
		t.Errorf("the error %q holds %q", err, text)
	}

	for _, entry := range h.auditTexts() {
		if strings.Contains(entry, text) {
			t.Errorf("the audit entry %s holds %q", entry, text)
		}
	}
}

// TestFetchPassesTheDialGuardForLoopbackInATest is the removal test of the
// dial guard: with the loopback rule of the tests, the name that resolves to
// 127.0.0.1 gets a connection. It shows that the checks of zero connections
// above can fail. The listener closes the connection, so the fetch fails
// with the error of a failed connection, and no denial entry.
func TestFetchPassesTheDialGuardForLoopbackInATest(t *testing.T) {
	t.Parallel()

	for _, form := range []repositoryForm{asPath, asAddress} {
		t.Run(string(form), func(t *testing.T) {
			t.Parallel()

			s := strict(loopback)
			s.rules.LoopbackForTests = true

			h, accepts, res := fetchResolved(t, s, form)
			wantConnectionError(t, h, res)
			h.wantDenials(t)

			if n := accepts(); n < 1 {
				t.Fatalf("the listener accepted %d connections, want 1 or more", n)
			}
		})
	}
}

// TestFetchGivesOneTextForEachFailedConnection checks that the caller gets
// the same error for a name that does not resolve, a port with no listener,
// a server with a certificate that is not trusted, and an address that the
// rules refuse. Only the refusal writes a denial entry, and only the other
// causes go to the log of the server.
func TestFetchGivesOneTextForEachFailedConnection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		fetch   func(t *testing.T) (*harness, result)
		denials []string
		logged  bool
	}{
		{"a name that does not resolve", func(t *testing.T) (*harness, result) {
			t.Helper()

			h, _, res := fetchResolved(t, strict(), asPath)

			return h, res
		}, nil, true},
		{"a port with no listener", func(t *testing.T) (*harness, result) {
			t.Helper()

			s := strict(loopback)
			s.rules.LoopbackForTests = true
			h := newHarness(t, s)
			h.forge.set(func(f *fakeForge) { f.base = "https://" + rebindName + ":" + closedPort(t) })

			return h.fetched(t.Context(), request(testRepository, scriptedCommit()))
		}, nil, true},
		{"a certificate that is not trusted", func(t *testing.T) (*harness, result) {
			t.Helper()

			host := serve(t, rebindName, goodScript()).givesToken()
			s := local(host)
			s.roots = nil
			h := newHarness(t, s, host)

			return h.fetched(t.Context(), request(testRepository, scriptedCommit()))
		}, nil, true},
		{"an address that the rules refuse", func(t *testing.T) (*harness, result) {
			t.Helper()

			h, _, res := fetchResolved(t, strict("10.0.0.5"), asPath)

			return h, res
		}, []string{gitfetch.ReasonAddressRefused}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, res := tt.fetch(t)
			wantConnectionError(t, h, res)
			h.wantDenials(t, tt.denials...)

			if logged := strings.Contains(h.logs.String(), "cause="); logged != tt.logged {
				t.Errorf("the log of the server is %q, want a cause: %t", h.logs.String(), tt.logged)
			}

			for _, host := range h.hosts {
				if n := len(host.requests()); n != 0 {
					t.Errorf("the Git host got %d requests, want 0", n)
				}
			}
		})
	}
}

// writtenAddresses returns the repository addresses that the outbound
// address rules refuse as they are written: a host that is an address or a
// number, the name localhost, a scheme that is not https, user information,
// a fragment, and a text that is not a URL.
func writtenAddresses() map[string]string {
	withUser := fakecred.URL("https", "git", fakeToken(), "example.com", "/acme/infra.git")

	return map[string]string{
		"a decimal number as the host":         "https://2130706433/acme/infra.git",
		"a hexadecimal number as the host":     "https://0x7f000001/acme/infra.git",
		"hexadecimal and decimal parts":        "https://0x7f.1/acme/infra.git",
		"an octal number as the host":          "https://017700000001/acme/infra.git",
		"a short IPv4 form":                    "https://127.1/acme/infra.git",
		"the loopback address":                 "https://127.0.0.1/acme/infra.git",
		"the loopback address with a port":     "https://127.0.0.1:8443/acme/infra.git",
		"a private address":                    "https://10.0.0.5/acme/infra.git",
		"the metadata address":                 "https://169.254.169.254/latest/meta-data",
		"the unspecified address":              "https://0.0.0.0/acme/infra.git",
		"the IPv6 loopback address":            "https://[::1]/acme/infra.git",
		"a link-local IPv6 address":            "https://[fe80::1]/acme/infra.git",
		"a unique local IPv6 address":          "https://[fc00::1]/acme/infra.git",
		"a mapped private address":             "https://[::ffff:10.0.0.5]/acme/infra.git",
		"a mapped metadata address":            "https://[::ffff:169.254.169.254]/acme/infra.git",
		"a NAT64 address":                      "https://[64:ff9b::a00:5]/acme/infra.git",
		"the name localhost":                   "https://localhost/acme/infra.git",
		"the name localhost in capital":        "https://LOCALHOST/acme/infra.git",
		"the name localhost with a dot":        "https://localhost./acme/infra.git",
		"a name below localhost":               "https://git.localhost/acme/infra.git",
		"the scheme http":                      "http://example.com/acme/infra.git",
		"the scheme git":                       "git://example.com/acme/infra.git",
		"the scheme ssh":                       "ssh://example.com/acme/infra.git",
		"the scheme file":                      "file:///etc/passwd",
		"no scheme":                            "://example.com/acme/infra.git",
		"no host":                              "https:///acme/infra.git",
		"user information":                     withUser,
		"a fragment":                           "https://example.com/acme/infra.git#main",
		"a line feed":                          "https://example.com/acme/infra.git\n",
		"a space in the host":                  "https://exa mple.com/acme/infra.git",
		"an address longer than the limit":     "https://example.com/" + strings.Repeat("a", egress.MaxURLBytes),
		"the git address, that the rules stop": "https://localhost:8443/acme/infra.git",
	}
}

// TestFetchRefusesAWrittenAddress checks the outbound address rules on the
// address of the repository as it is written. The fetch fails for good, asks
// the forge for no token, sends no request and writes a denial entry. The
// last row is the git address of the connection itself: the rules come
// before the token.
func TestFetchRefusesAWrittenAddress(t *testing.T) {
	t.Parallel()

	for name, repository := range writtenAddresses() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, strict(loopback))
			h.forge.set(func(f *fakeForge) { f.base = "https://localhost:8443" })

			res := h.fetch(t.Context(), request(repository, scriptedCommit()))
			h.wantClass(t, res, classFailed)
			h.wantDenials(t, gitfetch.ReasonAddressRefused)

			if names := h.forge.tokenNames(); len(names) != 0 {
				t.Errorf("SharedRepoToken got the names %q, want no call", names)
			}

			if errors.Is(res.err, gitfetch.ErrConnection) {
				t.Errorf("Fetch = %v, want an error that the durable fetch does not try again", res.err)
			}
		})
	}
}

// refusal is one fetch that a rule refuses, with the class of its denial
// entry. tune changes the fakes and the request before the fetch.
type refusal struct {
	name  string
	class string
	want  string
	// hidden lists the texts that the entry must not hold: the address
	// that the name resolved to, and the target of a redirect. The entry
	// holds the host of the repository as it is written.
	hidden []string
	fetch  func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result)
}

// tuned runs the fetch of r with h after tune changed them.
func tuned(
	t *testing.T,
	h *harness,
	r source.Request,
	tune func(h *harness, r *source.Request),
) (*harness, source.Request, result) {
	t.Helper()

	if tune != nil {
		tune(h, &r)
	}

	res := h.fetch(t.Context(), r)

	return h, r, res
}

// refusals returns one fetch for each place where the adapter refuses.
func refusals() []refusal {
	return []refusal{
		{
			"the name resolves to a refused address", gitfetch.ReasonAddressRefused, classRetry,
			[]string{"10.0.0.5"},
			func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result) {
				t.Helper()

				port, _ := countingListener(t)
				h := newHarness(t, strict("10.0.0.5"))
				h.forge.set(func(f *fakeForge) { f.base = "https://" + rebindName + ":" + port })

				return tuned(t, h, request(testRepository, scriptedCommit()), tune)
			},
		},
		{
			"the address of the repository is refused as it is written", gitfetch.ReasonAddressRefused,
			classFailed,
			nil,
			func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result) {
				t.Helper()

				h := newHarness(t, strict(loopback))

				return tuned(t, h, request("https://169.254.169.254/acme/infra.git", scriptedCommit()), tune)
			},
		},
		{
			"the git address of the forge is refused as it is written", gitfetch.ReasonAddressRefused,
			classFailed,
			nil,
			func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result) {
				t.Helper()

				h := newHarness(t, strict(loopback))
				h.forge.set(func(f *fakeForge) { f.base = "https://localhost:8443" })

				return tuned(t, h, request(testRepository, scriptedCommit()), tune)
			},
		},
		{
			"the API address of the forge is refused for the token", gitfetch.ReasonAPIAddressRefused,
			classFailed,
			nil,
			func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result) {
				t.Helper()

				h := newHarness(t, strict(loopback))
				h.forge.set(func(f *fakeForge) {
					f.base = "https://git.example.com"
					f.tokenErr = fmt.Errorf("%w: %w", forge.ErrInvalid, forge.ErrAddressRefused)
				})

				return tuned(t, h, request(testRepository, scriptedCommit()), tune)
			},
		},
		{
			"the Git host answers a redirect", gitfetch.ReasonRedirect, classFailed,
			[]string{"/moved"},
			func(t *testing.T, tune func(h *harness, r *source.Request)) (*harness, source.Request, result) {
				t.Helper()

				host := serve(t, "example.com", script{
					advert: canned{status: http.StatusFound, contentType: "", body: "", location: "/moved"},
					answer: goodScript().answer,
				}).givesToken()

				return tuned(t, newHarness(t, local(host), host), request(testRepository, scriptedCommit()), tune)
			},
		},
	}
}

// TestRefusalWritesADenialEntry checks the audit entry of each refusal: the
// action, the kind, the outcome, the namespace, the connection and the class
// of the refusal come from the adapter, and who asked comes from the entry
// of the caller. The entry holds no token, no address and no host. A
// failure of the audit log is counted and does not change the refusal.
func TestRefusalWritesADenialEntry(t *testing.T) {
	t.Parallel()

	for _, tt := range refusals() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, r, res := tt.fetch(t, nil)
			h.wantClass(t, res, tt.want)
			wantDenialEntry(t, h, r.Connection, tt.class)

			for _, text := range tt.hidden {
				wantNoText(t, h, nil, text)
			}
		})

		t.Run(tt.name+", and the namespace is not there", func(t *testing.T) {
			t.Parallel()

			wantLostEntry(t, &tt, func(h *harness, _ *source.Request) {
				err := fmt.Errorf("read: %w", namespace.ErrNotFound)
				h.namespaces.err.Store(&err)
			})
		})

		t.Run(tt.name+", and the audit log fails", func(t *testing.T) {
			t.Parallel()

			wantLostEntry(t, &tt, func(h *harness, _ *source.Request) { h.audit.err = io.ErrClosedPipe })
		})

		t.Run(tt.name+", and the connection ID has hidden characters", func(t *testing.T) {
			t.Parallel()

			h, _, res := tt.fetch(t, func(_ *harness, r *source.Request) { r.Connection = "conn\u202e-9\r\n\x00x" })
			h.wantClass(t, res, tt.want)
			wantDenialEntry(t, h, "conn-9x", tt.class)
		})
	}
}

// wantLostEntry runs the refusal tt with a fault of the audit log, and
// checks that the adapter counts one lost entry and gives the same error as
// with no fault.
func wantLostEntry(t *testing.T, tt *refusal, fault func(h *harness, r *source.Request)) {
	t.Helper()

	_, _, plain := tt.fetch(t, nil)
	h, _, res := tt.fetch(t, fault)

	h.wantClass(t, res, tt.want)

	if res.err == nil || plain.err == nil || stable(res.err.Error()) != stable(plain.err.Error()) {
		t.Errorf("Fetch = %v with a fault of the audit log, want the error %v", res.err, plain.err)
	}

	if n := h.lost.Load(); n != 1 {
		t.Errorf("the adapter counted %d lost audit entries, want 1", n)
	}

	if entries := h.audit.entries(); len(entries) != 0 {
		t.Errorf("the audit log holds %+v, want no entry", entries)
	}
}

// stable returns text with each digit removed, so that two error texts with
// another port compare as equal.
func stable(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}

		return r
	}, text)
}

// wantDenialEntry fails the test when the audit log of h does not hold
// exactly one denial entry of class for connection.
func wantDenialEntry(t *testing.T, h *harness, connection, class string) {
	t.Helper()

	h.wantDenials(t, class)

	got := h.audit.entries()[0]
	e, caller := got.entry, callerEntry()

	for _, c := range []struct {
		field     string
		got, want any
	}{
		{"action", e.Action, gitfetch.ActionFetch},
		{"kind", e.Kind, audit.KindSecurity},
		{"outcome", e.Outcome, audit.OutcomeDenied},
		{"namespace", e.Namespace, testNamespace},
		{"object ID", e.ObjectID, connection},
		{"reason", e.Reason, "the server refused the fetch of the source: " + class},
		{"time", e.At, testNow()},
		{"number of changes", len(e.Changes), 1},
		{"keys of the changes", changeKeys(e.Changes), "host"},
		{"subject", e.Subject, caller.Subject},
		{"IdP subject", e.IDPSubject, caller.IDPSubject},
		{"token ID", e.TokenID, caller.TokenID},
		{"job ID", e.JobID, caller.JobID},
		{"request ID", e.RequestID, caller.RequestID},
		{"channel", e.Channel, caller.Channel},
		{"principal kind", e.PrincipalKind, caller.PrincipalKind},
		{"user agent", e.UserAgent, caller.UserAgent},
		{"fence", got.fence, namespace.Fence{Namespace: testNamespace, FailoverVersion: testFailover}},
	} {
		if c.got != c.want {
			t.Errorf("the %s of the denial entry is %v, want %v", c.field, c.got, c.want)
		}
	}

	if e.Object == "" || e.Object == caller.Object || !strings.Contains(e.Object, string(testNamespace)) {
		t.Errorf("the object of the denial entry is %q, want the namespace of the request", e.Object)
	}

	if err := e.Validate(); err != nil {
		t.Errorf("the denial entry is not valid: %v", err)
	}
}

// TestRefusalAfterTheContextEndedWritesADenialEntry checks that a refusal
// gets its audit entry also when the context of the fetch ended. The fakes
// of the audit log fail for a context that ended.
func TestRefusalAfterTheContextEndedWritesADenialEntry(t *testing.T) {
	t.Parallel()

	h := newHarness(t, strict(loopback))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	r := request("https://169.254.169.254/acme/infra.git", scriptedCommit())
	res := h.fetch(ctx, r)
	h.wantClass(t, res, classFailed)
	wantDenialEntry(t, h, r.Connection, gitfetch.ReasonAddressRefused)
}

// TestRefusedAPIAddressNamesTheRepositoryHost checks the host of the audit entry and
// the log line of a fetch whose API address the rules refuse.
func TestRefusedAPIAddressNamesTheRepositoryHost(t *testing.T) {
	t.Parallel()

	h := newHarness(t, strict(loopback))
	h.forge.set(func(f *fakeForge) {
		f.base = "https://git.example.com"
		f.tokenErr = fmt.Errorf("%w: %w", forge.ErrInvalid, forge.ErrAddressRefused)
	})

	h.wantClass(t, h.fetch(t.Context(), request(testRepository, scriptedCommit())), classFailed)
	h.wantDenials(t, gitfetch.ReasonAPIAddressRefused)

	if got := h.audit.entries()[0].entry.Changes[0].New; got != "git.example.com" {
		t.Errorf("the host of the entry is %v, want git.example.com", got)
	}

	log := h.logs.String()
	if !strings.Contains(log, forge.ErrAddressRefused.Error()) || !strings.Contains(log, "host=git.example.com") {
		t.Errorf("the log = %q, want the host and the refusal", log)
	}
}

// redirectCase is one redirect of the Git host.
type redirectCase struct {
	status int
	// method is the request that gets the redirect: the GET or the POST.
	method string
	target string
}

// TestFetchFollowsNoRedirect checks that a redirect of the Git host ends the
// fetch for good, for each redirect status, on each of the two requests, to
// the same host, another host, an address with no TLS and a private address.
// No server gets a request after the redirect, so the token goes nowhere,
// and the fetch writes a denial entry.
func TestFetchFollowsNoRedirect(t *testing.T) {
	t.Parallel()

	statuses := []int{
		http.StatusMultipleChoices, http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	}

	for _, status := range statuses {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, target := range []string{"same host", "other host", "no TLS", "private address"} {
				tt := redirectCase{status: status, method: method, target: target}

				t.Run(fmt.Sprintf("%d on the %s to %s", status, method, target), func(t *testing.T) {
					t.Parallel()

					runRedirectCase(t, tt)
				})
			}
		}
	}
}

func runRedirectCase(t *testing.T, tt redirectCase) {
	t.Helper()

	other := serve(t, "other.example.com", goodScript())
	plain := servePlain(t, "example.com", goodScript())
	targets := map[string]string{
		"same host":       "/moved",
		"other host":      other.base,
		"no TLS":          plain.base,
		"private address": "https://10.0.0.5",
	}

	host := serve(t, "example.com", redirects(tt, targets[tt.target])).givesToken()
	h := newHarness(t, local(host), host, other, plain)

	res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
	h.wantClass(t, res, classFailed)
	h.wantDenials(t, gitfetch.ReasonRedirect)

	if !errors.Is(res.err, gitwire.ErrRedirect) {
		t.Errorf("Fetch = %v, want gitwire.ErrRedirect", res.err)
	}

	want := []string{http.MethodGet}
	if tt.method == http.MethodPost {
		want = []string{http.MethodGet, http.MethodPost}
	}

	reqs := host.requests()
	got := make([]string, 0, len(reqs))

	for _, r := range reqs {
		got = append(got, r.method)

		if strings.HasPrefix(r.path, "/moved") {
			t.Errorf("the Git host got %s %s: the fetch followed the redirect", r.method, r.path)
		}
	}

	if !slices.Equal(got, want) {
		t.Errorf("the Git host got the requests %q, want %q and none after the redirect", got, want)
	}

	if n := len(other.requests()) + len(plain.requests()); n != 0 {
		t.Errorf("the targets of the redirect got %d requests, want 0", n)
	}
}

// redirects returns a Git host that answers the request with the method of
// tt with a redirect to the same path of base, and serves the smallest pack
// for every other request, also below /moved.
func redirects(tt redirectCase, base string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != tt.method || strings.HasPrefix(r.URL.Path, "/moved") {
			goodScript().ServeHTTP(w, r)

			return
		}

		drain(r)

		w.Header().Set("Location", base+r.URL.RequestURI())
		w.WriteHeader(tt.status)
	})
}

// tokenCase is one address of a repository, with the names that the forge
// must get a token request for.
type tokenCase struct {
	name string
	// forge changes the fake forge, whose git address is the first server.
	forge      func(f *fakeForge, first *gitHost)
	repository func(first, second *gitHost) string
	// tokens lists the repository names that SharedRepoToken must get.
	tokens []string
	// want is the class of the error, or empty for a row that does not
	// check it.
	want string
}

func tokenCases() []tokenCase {
	onFirst := func(path string) func(first, second *gitHost) string {
		return func(first, _ *gitHost) string { return first.base + path }
	}

	portOnly := func(g *gitHost) string { return g.host[strings.LastIndex(g.host, ":"):] }

	return []tokenCase{
		{"the git address, as the control", nil, onFirst("/acme/infra.git"), []string{testRepository}, classOK},
		{
			"the git address with an escaped dot",
			nil,
			onFirst("/acme/infra%2Egit"),
			nil,
			classFailed,
		},
		{"another host name with the same address", nil, func(first, _ *gitHost) string {
			return "https://other.example.com" + portOnly(first) + "/acme/infra.git"
		}, nil, classOK},
		{"a longer host name that starts with the host", nil, func(first, _ *gitHost) string {
			return "https://example.com.other.example.com" + portOnly(first) + "/acme/infra.git"
		}, nil, classRetry},
		{"the host with a dot at its end", nil, func(first, _ *gitHost) string {
			return "https://example.com." + portOnly(first) + "/acme/infra.git"
		}, nil, classOK},
		{"the same host with another port", nil, func(_, second *gitHost) string {
			return second.base + "/acme/infra.git"
		}, nil, classOK},
		{"more parts before the path", nil, onFirst("/mirror/acme/infra.git"), nil, classFailed},
		{"more parts after the path", nil, onFirst("/acme/infra.git/objects"), nil, classFailed},
		{"a path that goes up", nil, onFirst("/acme/../acme/infra.git"), nil, ""},
		{"a path with one part", nil, onFirst("/infra.git"), nil, classFailed},
		{"the forge keeps its repositories below a prefix", func(f *fakeForge, first *gitHost) {
			f.base = first.base + "/scm"
		}, onFirst("/acme/infra.git"), nil, classOK},
		{"the prefix of the forge in the address", func(f *fakeForge, first *gitHost) {
			f.base = first.base + "/scm"
		}, onFirst("/scm/acme/infra.git"), nil, classFailed},
		{"a path that differs by letter case", func(f *fakeForge, _ *gitHost) {
			f.lower = true
		}, onFirst("/ACME/infra.git"), nil, ""},
		{"the forge gives an address with no TLS", func(f *fakeForge, first *gitHost) {
			f.fixed = "http://" + first.host + "/acme/infra.git"
		}, onFirst("/acme/infra.git"), nil, classOK},
		{"the forge gives an address of another host", func(f *fakeForge, _ *gitHost) {
			f.fixed = "https://git.example.com/acme/infra.git"
		}, onFirst("/acme/infra.git"), nil, classOK},
		{"the forge gives an address with no host", func(f *fakeForge, _ *gitHost) {
			f.fixed = "/acme/infra.git"
		}, onFirst("/acme/infra.git"), nil, classOK},
		{"the forge refuses the name", func(f *fakeForge, _ *gitHost) {
			f.urlErr = forge.ErrInvalid
		}, onFirst("/acme/infra.git"), nil, classOK},
	}
}

// TestTokenOnlyForTheGitAddress checks that a repository address gets the
// token of the connection only when it is the git address that the Forge
// port gives for the repository of its path. For every other address, the
// fetch asks the forge for no token, and no request carries the header
// Authorization. The Git host needs no token, so a fetch with no token
// passes when the address has the repository.
func TestTokenOnlyForTheGitAddress(t *testing.T) {
	t.Parallel()

	r := newRepo(t, source.FormatSHA1)

	for _, tt := range tokenCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			runTokenCase(t, r, &tt)
		})
	}
}

func runTokenCase(t *testing.T, r *repo, tt *tokenCase) {
	t.Helper()

	first := serve(t, "example.com", r).givesToken()
	second := serve(t, "example.com", r)
	h := newHarness(t, local(first), first, second)

	if tt.forge != nil {
		h.forge.set(func(f *fakeForge) { tt.forge(f, first) })
	}

	res := h.fetch(t.Context(), r.request(tt.repository(first, second), r.head))
	h.noSecret(t, res.err)
	h.wantDenials(t)

	if tt.want != "" {
		h.wantClass(t, res, tt.want)
	}

	if names := h.forge.tokenNames(); !slices.Equal(names, tt.tokens) {
		t.Errorf("SharedRepoToken got the names %q, want %q", names, tt.tokens)
	}

	// Only a fetch that got a token and that the client sent carries it, on
	// the GET and on the POST.
	sent := 0
	if len(tt.tokens) != 0 && tt.want == classOK {
		sent = 2
	}

	if n := first.authorized() + second.authorized(); n != sent {
		t.Errorf("%d requests carried the header Authorization, want %d", n, sent)
	}
}

// TestFetchRefusesAnUncheckedMaxPack gives the adapter a byte limit that New
// refuses, as if New did not check it. Fetch must refuse it before it opens
// the forge connection or sends a request to the Git host.
func TestFetchRefusesAnUncheckedMaxPack(t *testing.T) {
	t.Parallel()

	for _, limit := range []int64{source.MaxPack + 1, math.MaxInt64, 0, -1} {
		t.Run(strconv.FormatInt(limit, 10), func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", goodScript()).givesToken()
			h := newHarness(t, local(host), host)
			h.adapter.SetMaxPackForTest(limit)

			res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
			h.wantClass(t, res, classInvalid)
			h.wantDenials(t)

			if !errors.Is(res.err, portsource.ErrInvalid) {
				t.Errorf("Fetch = %v, want portsource.ErrInvalid", res.err)
			}

			if n := h.conns.opens(); n != 0 {
				t.Errorf("the adapter opened %d forge connections, want 0", n)
			}

			if n := len(host.requests()); n != 0 {
				t.Errorf("the Git host got %d requests, want 0", n)
			}
		})
	}
}

// TestFetchStopsAtMaxPack checks the byte limit of the adapter against git
// http-backend: the fetch of a pack above the limit ends with
// source.ErrTooLarge, and the writer never gets more bytes than the limit.
func TestFetchStopsAtMaxPack(t *testing.T) {
	t.Parallel()

	r := newRepo(t, source.FormatSHA1)

	for maxPack, want := range map[int64]string{
		1:        classTooLarge,
		1024:     classTooLarge,
		200_000:  classTooLarge,
		64 << 20: classOK,
		0:        classOK,
	} {
		t.Run(strconv.FormatInt(maxPack, 10), func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", needsToken(r)).givesToken()
			s := local(host)
			s.maxPack = maxPack
			h := newHarness(t, s, host)

			res := h.fetch(t.Context(), r.request(testRepository, r.head))
			h.wantClass(t, res, want)
			h.wantDenials(t)

			if maxPack != 0 && int64(len(res.pack)) > maxPack {
				t.Errorf("the writer got %d bytes, more than the limit of %d", len(res.pack), maxPack)
			}

			if want == classOK {
				wantPack(t, r, res)
			}
		})
	}
}

// stallCase is one place where the Git host stops to answer.
type stallCase struct {
	name        string
	afterAdvert bool
	headers     bool
	part        string
}

func stallCases() []stallCase {
	return []stallCase{
		{"before the header of the first answer", false, false, ""},
		{"after the header of the first answer", false, true, ""},
		{"in the advertisement", false, true, pkt("version 2\n")},
		{"before the header of the pack answer", true, false, ""},
		{"after the header of the pack answer", true, true, ""},
		{"in the pack", true, true, pkt("packfile\n") + pkt("\x01"+smallPack()[:20])},
	}
}

// The limits of the stall tests. The fetch must end at the short limit, long
// before the other one.
const (
	shortLimit = 200 * time.Millisecond
	otherLimit = 20 * time.Second
	// tooLate is the time after which a fetch did not end at the short
	// limit.
	tooLate = 10 * time.Second
	// sentLimit is the idle time of a stall test that needs a request with
	// the token. The idle time starts before the request leaves. On a busy
	// machine the short limit can end the fetch before that.
	sentLimit = 2 * time.Second
)

// limitCase is one limit of the time of a fetch. cancel, when not zero, is
// the time after which the caller ends the fetch.
type limitCase struct {
	name    string
	timeout time.Duration
	idle    time.Duration
	cancel  time.Duration
	is      error
	isNot   error
}

// TestFetchStopsAtTheDeadline checks the time limits of the adapter against
// a Git host that stops to answer at each step of the fetch: the time limit
// of the whole fetch, the idle time, and the end of the context of the
// caller. Each error can pass, so the durable fetch tries again.
func TestFetchStopsAtTheDeadline(t *testing.T) {
	t.Parallel()

	limits := []limitCase{
		{"the time limit of the fetch", shortLimit, otherLimit, 0, context.DeadlineExceeded, gitwire.ErrStalled},
		{"the idle time", otherLimit, shortLimit, 0, gitwire.ErrStalled, context.DeadlineExceeded},
		{"the idle time with no time limit set", 0, shortLimit, 0, gitwire.ErrStalled, context.DeadlineExceeded},
		{"the caller ends the fetch", otherLimit, otherLimit, shortLimit, context.Canceled, gitwire.ErrStalled},
	}

	for _, limit := range limits {
		for _, stall := range stallCases() {
			t.Run(limit.name+" "+stall.name, func(t *testing.T) {
				t.Parallel()

				stopsAtLimit(t, limit, stall)
			})
		}
	}
}

func stopsAtLimit(t *testing.T, limit limitCase, stall stallCase) {
	t.Helper()

	host := serveStalls(t, stall.afterAdvert, stall.headers, stall.part).givesToken()
	s := local(host)
	s.timeout, s.idle = limit.timeout, limit.idle
	h := newHarness(t, s, host)

	// The limit of the case ends the fetch, and not the much longer deadline
	// of the test.
	outer, stop := context.WithTimeout(t.Context(), tooLate)
	defer stop()

	ctx, cancel := context.WithCancel(outer)
	defer cancel()

	if limit.cancel > 0 {
		timer := time.AfterFunc(limit.cancel, cancel)
		defer timer.Stop()
	}

	res := h.fetch(ctx, request(testRepository, scriptedCommit()))
	h.wantClass(t, res, classRetry)
	h.wantDenials(t)

	if !errors.Is(res.err, limit.is) || errors.Is(res.err, limit.isNot) {
		t.Errorf("Fetch = %v, want an error that is %q and not %q", res.err, limit.is, limit.isNot)
	}

	if errors.Is(res.err, gitfetch.ErrConnection) {
		t.Errorf("Fetch = %v, want the limit and not a failed connection", res.err)
	}

	if outer.Err() != nil {
		t.Errorf("the deadline of the test ended the fetch, want an end at the limit of %s", shortLimit)
	}
}

// secretCase is one fetch that fails while the token of the connection is in
// use.
type secretCase struct {
	name  string
	fetch func(t *testing.T) (*harness, result)
	// sent is true when the Git host must get the token before the fetch
	// fails: the row then shows that the token was in use.
	sent bool
}

// withHost returns the fetch of a repository of the connection from a Git
// host with handler, with the adapter of tune.
func withHost(handler http.Handler, tune func(s *setup)) func(t *testing.T) (*harness, result) {
	return func(t *testing.T) (*harness, result) {
		t.Helper()

		host := serve(t, "example.com", handler).givesToken()
		s := local(host)

		if tune != nil {
			tune(&s)
		}

		h := newHarness(t, s, host)

		return h.fetched(t.Context(), request(testRepository, scriptedCommit()))
	}
}

// echoes is a hostile Git host: it puts the password and the header
// Authorization of the request in its refusal. refusal makes the answer to
// the command fetch from the two.
func echoes(refusal func(password, authorization string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		body := refusal(password, r.Header.Get("Authorization"))

		goodScript().withAnswer(http.StatusOK, typeResult, body).ServeHTTP(w, r)
	})
}

// echoLine returns a refusal in the error line of the answer.
func echoLine(password, authorization string) string {
	return pkt("ERR denied for " + password + " and " + authorization + "\n")
}

// echoSection returns the password and the header in the name of a section
// that the client did not ask for, which is not an error line.
func echoSection(password, authorization string) string {
	return pkt("section-"+password+"-"+authorization+"\n") + pkt("packfile\n") + flush
}

// echoesInAdvert is a hostile Git host: it puts the password of the request
// in the object format of its capability advertisement.
func echoesInAdvert() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		body := pkt("version 2\n") + pkt("fetch=shallow\n") + pkt("object-format="+password+"\n") + flush

		goodScript().withAdvert(http.StatusOK, typeAdvert, body).ServeHTTP(w, r)
	})
}

// echoStream returns a refusal on the error stream of the pack.
func echoStream(password, authorization string) string {
	return pkt("packfile\n") + pkt("\x03denied for "+password+" and "+authorization+"\n") + flush
}

func secretCases() []secretCase {
	good := goodScript()
	text := "text/plain"

	withForge := func(change func(f *fakeForge)) func(t *testing.T) (*harness, result) {
		return func(t *testing.T) (*harness, result) {
			t.Helper()

			host := serve(t, "example.com", good).givesToken()
			h := newHarness(t, local(host), host)
			h.forge.set(change)

			return h.fetched(t.Context(), request(testRepository, scriptedCommit()))
		}
	}

	resolved := func(answers ...string) func(t *testing.T) (*harness, result) {
		return func(t *testing.T) (*harness, result) {
			t.Helper()

			h, _, res := fetchResolved(t, strict(answers...), asPath)

			return h, res
		}
	}

	return []secretCase{
		{"the status 401", withHost(good.withAdvert(http.StatusUnauthorized, text, "no"), nil), true},
		{"the status 403 on the pack", withHost(good.withAnswer(http.StatusForbidden, text, "no"), nil), true},
		{"the status 500", withHost(good.withAdvert(http.StatusInternalServerError, text, "no"), nil), true},
		{"an error line", withHost(good.withAnswer(http.StatusOK, typeResult, pkt("ERR no\n")), nil), true},
		{"the Git host echoes the token in its error line", withHost(echoes(echoLine), nil), true},
		{"the Git host echoes the token in its error stream", withHost(echoes(echoStream), nil), true},
		{"the Git host echoes the token in a section name", withHost(echoes(echoSection), nil), true},
		{"the Git host echoes the token in its object format", withHost(echoesInAdvert(), nil), true},
		{"protocol version 0", withHost(good.withAdvert(http.StatusOK, typeAdvert, pkt("# service=x\n")), nil), true},
		{"a pack that ends early", withHost(good.withAnswer(http.StatusOK, typeResult, pkt("packfile\n")), nil), true},
		{"a pkt-line that is not valid", withHost(good.withAnswer(http.StatusOK, typeResult, "zzzz"), nil), true},
		{"a pack above the limit", withHost(good, func(s *setup) { s.maxPack = 1 }), true},
		{"a redirect", withHost(script{
			advert: good.advert,
			answer: canned{status: http.StatusFound, contentType: "", body: "", location: "https://10.0.0.5/"},
		}, nil), true},
		{"a certificate that is not trusted", withHost(good, func(s *setup) { s.roots = nil }), false},
		{"a refused address", resolved("10.0.0.5"), false},
		{"a name that does not resolve", resolved(), false},
		{"a token with a line feed", withForge(func(f *fakeForge) {
			f.token.Value = []byte(fakeToken() + "\n")
		}), false},
		{"a token with a header after it", withForge(func(f *fakeForge) {
			f.token.Value = []byte(fakeToken() + "\r\nX-Token: " + fakeToken())
		}), false},
		{"a user name with a colon", withForge(func(f *fakeForge) { f.token.Username = "a:b" }), false},
		{"the forge fails after the token", withForge(func(f *fakeForge) {
			f.fixed = "http://example.com/acme/infra.git"
		}), false},
	}
}

// TestNoErrorHoldsTheToken checks, for each way that a fetch with the token
// of the connection can fail, that the text of the error, the log of the
// server and the audit entries do not hold the token, and that only the
// host of the git address got it. Every other test of the package runs the
// same check on each of its rows.
func TestNoErrorHoldsTheToken(t *testing.T) {
	t.Parallel()

	cases := secretCases()

	for _, stall := range stallCases() {
		cases = append(cases, secretCase{
			name: "a Git host that stops " + stall.name,
			fetch: func(t *testing.T) (*harness, result) {
				t.Helper()

				host := serveStalls(t, stall.afterAdvert, stall.headers, stall.part).givesToken()
				s := local(host)
				s.timeout, s.idle = otherLimit, sentLimit
				h := newHarness(t, s, host)

				return h.fetched(t.Context(), request(testRepository, scriptedCommit()))
			},
			sent: true,
		})
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, res := tt.fetch(t)
			if res.err == nil {
				t.Fatal("Fetch = nil error, want a fetch that fails")
			}

			h.noSecret(t, res.err)

			sent := 0
			for _, host := range h.hosts {
				sent += host.authorized()
			}

			if (sent > 0) != tt.sent {
				t.Errorf("%d requests carried the token, want some: %t", sent, tt.sent)
			}
		})
	}
}

// slowPack is a Git host that sends the start of the pack answer, waits for
// wait, and then sends the rest.
type slowPack struct {
	wait time.Duration
}

func (s slowPack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		goodScript().ServeHTTP(w, r)

		return
	}

	drain(r)
	w.Header().Set("Content-Type", typeResult)
	w.WriteHeader(http.StatusOK)
	send(w, pkt("packfile\n"))

	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	timer := time.NewTimer(s.wait)
	defer timer.Stop()

	select {
	case <-r.Context().Done():
		return
	case <-timer.C:
	}

	send(w, strings.TrimPrefix(packAnswer(smallPack()), pkt("packfile\n")))
}

// TestFetchOutlivesTheTimeOfASmallRequest checks that a fetch can take
// longer than the time limit that the HTTP client of the outbound address
// rules has for a small request: a pack can take longer, and only the time
// limit of the fetch and the idle time end it. The test takes more than
// that time limit, so the short mode skips it.
func TestFetchOutlivesTheTimeOfASmallRequest(t *testing.T) {
	t.Parallel()

	if testing.Short() {
		t.Skip("the test waits longer than the time limit of a small request")
	}

	host := serve(t, "example.com", slowPack{wait: egress.Timeout + 2*time.Second}).givesToken()
	h := newHarness(t, local(host), host)

	res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
	h.wantClass(t, res, classOK)

	if len(res.pack) != minPack {
		t.Errorf("the writer got %d bytes, want %d", len(res.pack), minPack)
	}
}

// changeKeys returns the keys of the changes of an audit entry, with a
// comma between them.
func changeKeys(changes []audit.Change) string {
	keys := make([]string, 0, len(changes))
	for _, c := range changes {
		keys = append(keys, c.Key)
	}

	return strings.Join(keys, ",")
}

// TestCutTokenIsRedacted checks that no part of the token stays when the git client cuts
// the message of the Git host in the middle of it, or when the token is longer than a
// message can be.
func TestCutTokenIsRedacted(t *testing.T) {
	t.Parallel()

	long := fakeToken() + strings.Repeat("z", 2*logtext.MaxBytes)

	for _, tt := range []struct {
		name  string
		value string
		echo  func(password, authorization string) string
	}{
		{"the token", fakeToken(), func(password, _ string) string { return password }},
		{"the header", fakeToken(), func(_, authorization string) string { return authorization }},
		{"a long token", long, func(password, _ string) string { return password }},
		{"the header of a long token", long, func(_, authorization string) string { return authorization }},
	} {
		// The message before the token ends 12 bytes before the cut. The header has
		// "Basic " before the token.
		pad := strings.Repeat("a", logtext.MaxBytes-18)

		for name, answer := range map[string]func(text string) string{
			"error line":   func(text string) string { return pkt("ERR " + text + "\n") },
			"error stream": func(text string) string { return pkt("packfile\n") + pkt("\x03"+text+"\n") + flush },
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				host := serve(t, "example.com", echoes(func(password, authorization string) string {
					return answer(pad + tt.echo(password, authorization))
				})).givesToken()
				h := newHarness(t, local(host), host)
				h.forge.set(func(f *fakeForge) { f.token.Value = []byte(tt.value) })

				res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))

				var failed *source.FailedError
				if !errors.As(res.err, &failed) {
					t.Fatalf("Fetch = %v, want a FailedError", res.err)
				}

				if text := failed.Text() + res.err.Error() + h.logs.String(); strings.Contains(text, "aaa") ||
					!strings.Contains(text, "the text of the error held the token and is removed") {
					t.Errorf("the text of the job, the error and the log = %q, want no text of the Git host", text)
				}
			})
		}
	}
}

// TestRedactedErrorKeepsItsClass checks that an error whose text held the
// token keeps the class of the git client and of the port, so that the
// durable fetch still tells a final failure from one that it retries.
func TestRedactedErrorKeepsItsClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.Handler
		want    []error
	}{
		{"object format", echoesInAdvert(), []error{source.ErrFetchFailed, gitwire.ErrUnsupported}},
		{"section name", echoes(echoSection), []error{gitwire.ErrProtocol}},
		{"error line", echoes(echoLine), []error{source.ErrFetchFailed, gitwire.ErrRemote}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, res := withHost(tt.handler, nil)(t)

			for _, want := range tt.want {
				if !errors.Is(res.err, want) {
					t.Errorf("Fetch = %v, want an error that is %q", res.err, want)
				}
			}

			if strings.Contains(fmt.Sprintf("%#v", res.err), fakeToken()) {
				t.Error("the error holds the token")
			}
		})
	}
}
