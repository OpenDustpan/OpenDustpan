package triggersvc

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// ErrFork reports a push of a review request whose head is not in the
// repository of its base. Such a push starts no plan.
var ErrFork = errors.New("the head of the review request is not in its repository")

// Push is a new head of a review request, with the facts that the server read
// from the Git host. A webhook is only a hint: the caller checks each field
// against an answer of the API.
type Push struct {
	Namespace namespace.Name
	// Connection is the ID of the Git host connection that read the facts.
	Connection string
	// Host is the host of the clone URL of the repository, with its port when
	// that is not 443, for example github.com or git.example.com:8443. It is not
	// the host of the API.
	Host string
	// Repository is the path of the repository, for example acme/infra. The unit
	// settings hold a name and no stable ID, so a unit whose settings have an
	// earlier name of the repository gets PushOtherRepository.
	Repository string
	// Target is the short name of the branch that the review request merges into,
	// for example main.
	Target string
	// SameRepository is true when the head is in the repository of the base. The
	// zero value is false, so a caller that does not know gets ErrFork.
	SameRepository bool
	// Files are the files that the review request changes, from the root of the
	// repository. The old name of a renamed file counts too.
	Files []forge.ChangedFile
	// FilesComplete is true when Files is the full list. The zero value is false,
	// and each path then counts as changed, so that a list that is missing or too
	// large never skips a plan. A Git host can cut its list and give no error, so
	// the caller sets this only when it knows that nothing is missing.
	// forge.Comparison.Truncated is about the text of the patch, not the list.
	FilesComplete bool
}

// Validate returns ErrFork for a push from a fork or from an unknown
// repository, and an error that wraps trigger.ErrInvalid for a push with an empty
// field, a repository that is no path of two or more parts, or a target that is a
// full ref.
func (p *Push) Validate() error {
	if !p.SameRepository {
		return ErrFork
	}

	if p.Namespace == "" || p.Connection == "" || p.Host == "" || p.Repository == "" || p.Target == "" {
		return fmt.Errorf(
			"%w: a push names its namespace, connection, host, repository and target branch",
			trigger.ErrInvalid,
		)
	}

	if owner, name, ok := strings.Cut(repositoryPath(p.Repository), "/"); !ok || owner == "" || name == "" {
		return fmt.Errorf("%w: the repository of a push is a path such as acme/infra", trigger.ErrInvalid)
	}

	if strings.HasPrefix(p.Target, "refs/") {
		return fmt.Errorf("%w: the target of a push is the short name of a branch", trigger.ErrInvalid)
	}

	return nil
}

// PushMatch says if a push matters to a trigger, and why not. The zero value is
// no valid result.
type PushMatch string

// The results of MatchPush.
const (
	// PushMatches is the result for a push that matters to the trigger.
	PushMatches PushMatch = "matches"
	// PushPathsUnknown is the result for a push to the repository and the branch
	// of the unit whose changed files the server cannot compare with the paths:
	// the list is not complete, a name is one that no pattern can name, or the
	// compare needs too much work. It starts a plan, as PushMatches does.
	PushPathsUnknown PushMatch = "paths-unknown"
	// PushDisabled is the result for a trigger that is off.
	PushDisabled PushMatch = "disabled"
	// PushNoLocation is the result for a unit whose settings name no connection,
	// no repository or no branch.
	PushNoLocation PushMatch = "no-code-location"
	// PushOtherConnection is the result for a unit of another Git host connection.
	PushOtherConnection PushMatch = "other-connection"
	// PushOtherRepository is the result for a unit of another repository.
	PushOtherRepository PushMatch = "other-repository"
	// PushOtherBranch is the result for a unit that deploys from another branch
	// than the target of the review request.
	PushOtherBranch PushMatch = "other-branch"
	// PushOtherPaths is the result for a push that changes no path that the
	// trigger watches.
	PushOtherPaths PushMatch = "other-paths"
)

// Starts reports whether a push with the result m starts a plan.
func (m PushMatch) Starts() bool {
	return m == PushMatches || m == PushPathsUnknown
}

// MatchPush reports if p matters to the trigger t: the review request targets
// the repository and the branch of the code location of the unit, and it changes
// a path that t watches. s is the settings record of the unit, or nil for a unit
// with no record. defaultConnection is the ID of the default connection of the
// namespace, or empty.
//
// It returns the errors of Push.Validate and of trigger.Trigger.Validate, and an
// error that wraps trigger.ErrInvalid for a trigger of another kind, or for a
// trigger or settings of another namespace or unit. For settings that are not
// valid, the error wraps unitsettings.ErrInvalid. It starts nothing.
func MatchPush(
	p *Push, t *trigger.Trigger, s *unitsettings.Settings, defaultConnection string,
) (PushMatch, error) {
	if err := p.belongsTo(t, s); err != nil {
		return "", err
	}

	if !t.Enabled {
		return PushDisabled, nil
	}

	// The namespace defaults and the other fields of the context do not change
	// the code location.
	var none unitsettings.NamespaceDefaults

	eff := unitsettings.Resolve(s, none, unitsettings.Context{
		DefaultConnection: defaultConnection, HasJobPool: false, DefaultFiles: nil,
	})

	switch {
	case eff.Connection.Value == "" || eff.Repository.Value == "" || eff.Ref.Value == "":
		return PushNoLocation, nil
	case eff.Connection.Value != p.Connection:
		return PushOtherConnection, nil
	case !sameRepository(eff.Repository.Value, p.Host, p.Repository):
		return PushOtherRepository, nil
	case strings.TrimPrefix(eff.Ref.Value, "refs/heads/") != p.Target:
		return PushOtherBranch, nil
	}

	return p.matchFiles(t, eff.Directory.Value), nil
}

// belongsTo checks p, t and s, and that they belong together. MatchPush gives
// the errors.
func (p *Push) belongsTo(t *trigger.Trigger, s *unitsettings.Settings) error {
	if err := p.Validate(); err != nil {
		return err
	}

	// Defense in depth: the store checks a trigger at each read. This check does
	// not rely on it, so a damaged filter never decides about a plan.
	if err := t.Validate(); err != nil {
		return err
	}

	// Defense in depth: the caller reads the triggers of one namespace and the
	// settings of each unit. This check does not rely on those reads, so a wrong
	// row never connects a push to a unit of another tenant.
	if t.Kind != trigger.KindReviewRequestPush || t.Unit.Namespace != p.Namespace || !settingsOf(t, s) {
		return fmt.Errorf("%w: trigger %s does not belong to this push", trigger.ErrInvalid, t.ID)
	}

	if s == nil {
		return nil
	}

	// Defense in depth: the save checks the settings. This check does not rely on
	// it, so a damaged row gives an error and not a push that matters to nobody.
	if err := s.Validate(); err != nil {
		return fmt.Errorf("the settings of the unit of trigger %s: %w", t.ID, err)
	}

	return nil
}

// settingsOf reports whether s is the record of the unit of t, or no record.
func settingsOf(t *trigger.Trigger, s *unitsettings.Settings) bool {
	return s == nil || (s.Unit.Namespace() == t.Unit.Namespace && s.Unit.Tool() == t.Unit.Tool &&
		s.Unit.UnitID() == t.Unit.ID)
}

// matchFiles compares the changed files with the paths that t watches. directory is
// the working directory of the unit, which t watches when it has no paths of its own.
func (p *Push) matchFiles(t *trigger.Trigger, directory string) PushMatch {
	if !p.FilesComplete {
		return PushPathsUnknown
	}

	names := make([]string, 0, len(p.Files))

	for _, file := range p.Files {
		names = append(names, file.Path)
		// A rename with no old path gives an empty name, which cannot be compared.
		if file.OldPath != "" || file.Status == forge.FileRenamed {
			names = append(names, file.OldPath)
		}
	}

	watched := t.Watches(names, directory)
	if watched == trigger.WatchedYes {
		return PushMatches
	}

	if watched == trigger.WatchedNo {
		return PushOtherPaths
	}

	return PushPathsUnknown
}

// sameRepository reports whether location, a path such as acme/infra or an https
// URL, names the repository path on host. The Git hosts do not tell upper case
// from lower case in a repository path, so the compare does not either.
func sameRepository(location, host, path string) bool {
	name := location

	if strings.Contains(location, "://") {
		u, err := url.Parse(location)
		// RawPath is set for a path with an escape such as %2F, which is not
		// the separator of the repository path.
		if err != nil || u.Scheme != "https" || u.RawPath != "" || hostOf(u.Host) != hostOf(host) {
			return false
		}

		name = u.Path
	}

	return repositoryPath(name) == repositoryPath(path)
}

// hostOf returns the form of a host that a compare uses: lower case, and without
// the default port of https or an empty port.
func hostOf(host string) string {
	return strings.TrimSuffix(strings.TrimSuffix(lowerASCII(host), ":443"), ":")
}

// repositoryPath returns the form of a repository path that a compare uses.
func repositoryPath(path string) string {
	return strings.TrimSuffix(strings.Trim(lowerASCII(path), "/"), ".git")
}

// lowerASCII changes the letters A to Z only. A full case fold would make two
// different names equal, for example a name with the Kelvin sign and one with a k.
func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}

		return r
	}, s)
}
