package principal

import (
	"fmt"
	"regexp"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// NamespaceSubjectPrefix starts the subject of each service principal of a
// namespace: the prefix and the ID of the principal, which never changes. So
// each record that keeps a subject keeps a stable ID, and a principal that a
// person deletes and makes again gets another subject. ValidateSubject refuses
// each other subject that starts with it.
const NamespaceSubjectPrefix = "namespace-principal:"

// maxNameLen is the maximum length of the short name of a service principal of
// a namespace.
const maxNameLen = 128

// namePattern is the form of a short name. It has no colon and no slash, so a
// name never looks like a subject with a prefix.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]*$`)

// IsNamespaceSubject reports whether s starts with NamespaceSubjectPrefix when
// the ASCII letters ignore case, with the rule of IsDevSubject.
func IsNamespaceSubject(s string) bool {
	return hasFoldedPrefix(s, NamespaceSubjectPrefix)
}

// refuseNamespaceSubject returns ErrReservedSubject for a subject that starts
// with NamespaceSubjectPrefix, in any case.
func refuseNamespaceSubject(s string) error {
	if !IsNamespaceSubject(s) {
		return nil
	}

	return fmt.Errorf("%w: %q starts with %q, which only the service principals of a namespace use",
		ErrReservedSubject, s, NamespaceSubjectPrefix)
}

// ValidateName reports whether name is a usable short name for a service
// principal of a namespace: 1 to 128 ASCII letters, digits and . _ @ + -,
// starting with a letter or a digit. It returns ErrInvalid for another form,
// and ErrReservedSubject for a name that people can read as the subject of a
// bootstrap admin token.
func ValidateName(name string) error {
	if len(name) > maxNameLen || !namePattern.MatchString(name) {
		return fmt.Errorf("%w: name %q: use 1 to %d ASCII letters, digits and . _ @ + -, "+
			"starting with a letter or a digit", ErrInvalid, name, maxNameLen)
	}

	if reservedSubject(name) {
		return fmt.Errorf("%w: %q can be read as the subject of a bootstrap admin token", ErrReservedSubject, name)
	}

	return nil
}

// namespaceService names the fields of a new service principal of a namespace.
// An empty display name takes the name.
type namespaceService struct {
	At          time.Time
	ID          string
	Name        string
	DisplayName string
	Namespace   namespace.Name
}

// newNamespaceService returns a new service principal of a namespace. It makes
// the subject from the ID: a caller cannot choose it. It returns ErrInvalid or
// ErrReservedSubject for a field that is not valid.
func newNamespaceService(in namespaceService) (Principal, error) {
	displayName := in.DisplayName
	if displayName == "" {
		displayName = in.Name
	}

	p := Principal{
		CreatedAt: in.At, UpdatedAt: in.At, DisabledAt: time.Time{}, ID: in.ID,
		Subject: NamespaceSubjectPrefix + in.ID, DisplayName: displayName, Kind: KindService, Source: SourceLocal,
		Namespace: in.Namespace, GroupCount: 0, BreakGlass: false, name: in.Name,
	}

	if err := p.Validate(); err != nil {
		return Principal{}, err
	}

	return p, nil
}

// WithStoredName returns p with the name of its stored row. A store calls it
// for each row that it reads. Validate checks the result.
func (p Principal) WithStoredName(name string) Principal {
	p.name = name

	return p
}

// Name returns the short name of a service principal of a namespace. It is
// unique in the namespace among the principals that exist. It is a label for
// people: no code finds a principal by it alone. It is empty for each other
// principal.
func (p Principal) Name() string { return p.name }

// isNamespaceService reports whether p is a service principal of a namespace.
func (p Principal) isNamespaceService() bool {
	return p.Namespace != "" && p.Kind == KindService
}

// ListKey returns the key of p in the lists of its namespace: the name, or the
// subject of a principal with no name. It is unique among the principals of
// the namespace that exist.
func (p Principal) ListKey() string {
	if p.name != "" {
		return p.name
	}

	return p.Subject
}

// CheckNamespaceSubject reports whether the subject and the name of p agree
// with its home. The subject of a service principal of a namespace is
// NamespaceSubjectPrefix and its ID, and it has a name. Another principal has
// no name, and its subject does not start with the prefix. It returns
// ErrReservedSubject or ErrInvalid. A store calls it for each row that it
// inserts.
func CheckNamespaceSubject(p Principal) error {
	if p.isNamespaceService() {
		if p.Subject != NamespaceSubjectPrefix+p.ID {
			return fmt.Errorf("%w: the subject of a service principal of a namespace is %q and its ID",
				ErrReservedSubject, NamespaceSubjectPrefix)
		}

		return ValidateName(p.name)
	}

	if p.name != "" {
		return fmt.Errorf("%w: only a service principal of a namespace has a name", ErrInvalid)
	}

	return refuseNamespaceSubject(p.Subject)
}

// validateNamespaceService is Validate for a service principal of a namespace.
func (p Principal) validateNamespaceService() error {
	if !ValidID(p.ID) {
		return fmt.Errorf("%w: the ID of a principal starts with %q", ErrInvalid, IDPrefix)
	}

	if err := CheckNamespaceSubject(p); err != nil {
		return err
	}

	if p.Source != SourceLocal {
		return fmt.Errorf("%w: a service principal of a namespace has the source %q", ErrInvalid, SourceLocal)
	}

	return p.validateFields()
}
