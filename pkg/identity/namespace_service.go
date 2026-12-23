package identity

import (
	"context"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// CredentialServer is the credential of a principal that the server builds
// itself, in its own process: a housekeeping principal, and the run-as service
// principal of an automatic start. No client can present it. The authenticators never give it, and no
// token or session maps to it.
const CredentialServer Credential = "server"

// NamespaceServicePrefix starts a reserved subject. It was the subject of the
// namespace service principal, which no longer exists. The principal API, the
// token services, the session check and the Authorizer refuse a subject with
// this prefix, so no principal can take it.
const NamespaceServicePrefix = "system:namespace-service:"

// NamespaceServiceSubject returns the reserved subject of ns. It does not check
// ns.
func NamespaceServiceSubject(ns namespace.Name) string {
	return NamespaceServicePrefix + ns.String()
}

// IsNamespaceServiceSubject reports whether subject has the form of a reserved
// subject. The check uses the prefix only,
// ignoring case, so that no spelling of the prefix gets past a caller that
// refuses these subjects.
func IsNamespaceServiceSubject(subject string) bool {
	return len(subject) >= len(NamespaceServicePrefix) &&
		strings.EqualFold(subject[:len(NamespaceServicePrefix)], NamespaceServicePrefix)
}

// NamespaceServiceOf returns the namespace that subject names, and true when
// subject is exactly the reserved subject of a valid namespace.
func NamespaceServiceOf(subject string) (namespace.Name, bool) {
	rest, ok := strings.CutPrefix(subject, NamespaceServicePrefix)
	if !ok {
		return "", false
	}

	ns, err := namespace.ParseName(rest)
	if err != nil {
		return "", false
	}

	return ns, true
}

// NamespaceServiceRule denies every check of a principal whose subject has the
// form of a reserved subject, and asks Next for every other principal. No
// action is allowed for such a subject, also with the Admin flag set, and Next
// never sees it. Code gives no principal a grant.
//
// Defense in depth: the built-in authorizer of grants applies the same rule,
// and the principal API refuses the subject. This decorator stays so that an
// Authorizer of an embedder that does not know the rule, for example one that
// allows by the Admin flag, never gives such a principal an action.
type NamespaceServiceRule struct {
	Next Authorizer
}

var _ Authorizer = NamespaceServiceRule{Next: nil}

// Authorize implements Authorizer.
func (r NamespaceServiceRule) Authorize(ctx context.Context, p Principal, action Action, obj Object) error {
	if !IsNamespaceServiceSubject(p.Subject) {
		return r.Next.Authorize(ctx, p, action, obj)
	}

	return &DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

// ListObjects gives a principal with a reserved subject no object. It asks
// Next for every other principal.
func (r NamespaceServiceRule) ListObjects(ctx context.Context, p Principal, action Action) (Scope, error) {
	if IsNamespaceServiceSubject(p.Subject) {
		return Scope{
			Namespaces:  nil,
			Collections: nil,
			Units:       nil,
			Principals:  nil,
			every:       everyObject{set: false, except: nil},
		}, nil
	}

	scope, err := r.Next.ListObjects(ctx, p, action)
	if err != nil {
		return Scope{
			Namespaces:  nil,
			Collections: nil,
			Units:       nil,
			Principals:  nil,
			every:       everyObject{set: false, except: nil},
		}, fmt.Errorf(
			"list objects: %w",
			err,
		)
	}

	return scope, nil
}

// ScopeExact reports that the scope is exact when the scope of Next is exact.
func (r NamespaceServiceRule) ScopeExact() bool {
	return HasExactScope(r.Next)
}
