package runnerproxysvc

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Errors of the package. Their text is fixed: it holds no host, no address
// and no value of the assignment.
var (
	// ErrNoRules is the error for an assignment with no proxy rules. A claim
	// like that has no job proxy.
	ErrNoRules = errors.New("the assignment has no proxy rules, so no job proxy starts")
	// ErrAssignment is the error for a proxy assignment that the job proxy
	// does not accept. The claim fails before any step starts.
	ErrAssignment = errors.New("the proxy assignment is not valid")
	// ErrNoGuard is the error for a job proxy that has no outbound guard.
	ErrNoGuard = errors.New("the job proxy has no outbound guard")
)

const (
	// serverRuleID is the ID of the built-in tunnel rule to the server. A rule
	// of the job with this ID is refused.
	serverRuleID = "server-tunnel"
	// serverPort is the port of the server when the assignment names none.
	serverPort = 443
	// upstreamPort is the port of the upstream proxy when its URL names none.
	upstreamPort = 80
	// scopeNamespace and scopeUnit are the scopes of a proxy rule.
	scopeNamespace = "namespace"
	scopeUnit      = "unit"
)

// Needed reports whether the assignment needs a job proxy. A claim whose
// assignment has no proxy rules has none: the routing of its sandbox stays as
// it is.
func Needed(a *protocol.ProxyAssignment) bool {
	return len(a.Rules) > 0
}

// renderRules builds the rendered proxy rules of the job proxy: the rules of
// the assignment, then the one built-in tunnel rule to the server host. The
// rules of the job cannot widen the built-in rule: the rule set refuses a rule
// of the job that has its ID, and a rule of the job that names the host and
// the port of the server in another mode.
func renderRules(a *protocol.ProxyAssignment) (jobproxy.Rendered, jobproxy.Operation, error) {
	op := jobproxy.Operation(a.Operation)
	if !op.Valid() {
		return jobproxy.Rendered{}, "", fmt.Errorf("%w: the operation", ErrAssignment)
	}

	serverHost, port, err := serverTarget(a.ServerHost)
	if err != nil {
		return jobproxy.Rendered{}, "", err
	}

	set := jobproxy.RuleSet{Rules: make([]jobproxy.Rule, 0, len(a.Rules)+1)}

	for i := range a.Rules {
		r, rerr := ruleOf(&a.Rules[i])
		if rerr != nil {
			return jobproxy.Rendered{}, "", rerr
		}

		set.Rules = append(set.Rules, r)
	}

	allOps := []jobproxy.Operation{
		jobproxy.OperationPlan, jobproxy.OperationApply, jobproxy.OperationDestroy, jobproxy.OperationRefresh,
	}

	set.Rules = append(set.Rules, jobproxy.Rule{
		ID: serverRuleID, Operations: allOps,
		Host: serverHost, Port: port, Mode: jobproxy.ModeTunnel,
		Methods: nil, Paths: nil, Credential: "", ClientCertificate: "",
		ServerTrust: jobproxy.ServerTrustSystem,
	})

	rendered, err := jobproxy.Render(set, jobproxy.Vars{
		Tool: "", Namespace: "", Name: "", Labels: nil, Operation: op, Inputs: nil, Profiles: nil,
	})
	if err != nil {
		return jobproxy.Rendered{}, "", fmt.Errorf("%w: %w", ErrAssignment, err)
	}

	return rendered, op, nil
}

// ruleOf converts one rule of the assignment. It accepts the two scopes only.
func ruleOf(r *protocol.ProxyRule) (jobproxy.Rule, error) {
	if r.Scope != scopeNamespace && r.Scope != scopeUnit {
		return jobproxy.Rule{}, fmt.Errorf("%w: the scope of a rule", ErrAssignment)
	}

	ops := make([]jobproxy.Operation, 0, len(r.Operations))
	for _, o := range r.Operations {
		ops = append(ops, jobproxy.Operation(o))
	}

	return jobproxy.Rule{
		ID: r.ID, Operations: ops, Host: r.Host, Port: r.Port, Mode: jobproxy.Mode(r.Mode),
		Methods: append([]string(nil), r.Methods...), Paths: append([]string(nil), r.Paths...),
		Credential: r.Credential, ClientCertificate: r.ClientCertificate, ServerTrust: r.ServerTrust,
	}, nil
}

// serverTarget returns the host and the port of the server from the
// assignment: a host name, or a host name and a port.
func serverTarget(serverHost string) (string, int, error) {
	target := serverHost
	if !strings.Contains(target, ":") {
		target += ":" + strconv.Itoa(serverPort)
	}

	host, port, err := proxy.ParseConnectTarget(target)
	if err != nil {
		return "", 0, fmt.Errorf("%w: the server host", ErrAssignment)
	}

	return host, port, nil
}

// upstreamOf builds the upstream proxy of the pool. It returns false for an
// empty URL: the job proxy then connects to each host itself. The URL must be
// a plain "http" URL with a host, an optional port, no user information, no
// query and no fragment. The credential has its own path and goes in memory
// only.
func upstreamOf(raw string, cred *protocol.UpstreamCredentialResponse) (proxy.UpstreamProxy, bool, error) {
	none := proxy.UpstreamProxy{Host: "", Port: 0, Username: "", Password: ""}

	if raw == "" {
		if cred != nil {
			return none, false, fmt.Errorf("%w: a credential with no upstream proxy", ErrAssignment)
		}

		return none, false, nil
	}

	u, err := url.Parse(raw)
	if err != nil || !plainProxyURL(u) {
		return none, false, fmt.Errorf("%w: the upstream proxy URL", ErrAssignment)
	}

	port := upstreamPort

	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			return none, false, fmt.Errorf("%w: the upstream proxy port", ErrAssignment)
		}
	}

	up := proxy.UpstreamProxy{Host: u.Hostname(), Port: port, Username: "", Password: ""}
	if cred != nil {
		up.Username, up.Password = cred.Username, cred.Password
	}

	return up, true, nil
}

// plainProxyURL reports whether u is a plain "http" URL of a proxy: a host,
// and no user information, no path, no query and no fragment.
func plainProxyURL(u *url.URL) bool {
	return u.Scheme == "http" && u.User == nil && u.Hostname() != "" &&
		(u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" && u.Opaque == ""
}
