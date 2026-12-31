package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"opendustpan.org/opendustpan/internal/agentsvc"
	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/jobproxysvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/limitgroups"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// newGateConfigService returns the service of the gates, the access limits, the
// approval defaults and the approval rules over the namespace store, or nil when the store keeps no
// gate configuration. Both SQL adapters keep it. The server then mounts no
// route of the gate configuration.
func newGateConfigService(
	cfg *settings, namespaces *namespace.Service, principals *principal.Service, grants *access.Service,
) (*gate.ConfigService, error) {
	store, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		return nil, nil //nolint:nilnil // A store without gate configuration is a valid setup: the routes stay unmounted.
	}

	// The guard reads the setting freshAuthEnabled, the time of the sign-in of
	// the console session, and the step check of the request.
	guard, err := gateFreshGuardOf(cfg)
	if err != nil {
		return nil, fmt.Errorf("gate config service: %w", err)
	}

	fresh := func(ctx context.Context) error { return guard.Require(ctx, "") }

	dirs := NewApprovalDirectories(groupDirectory{groups: principals}, principalStoreOf(cfg))
	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store:      store,
		Namespaces: namespaces,
		Approvers:  dirs.Groups,
		Users:      dirs.Users,
		Engine:     newGateEngine(),
		// The service checks the groups of an access limit for each save
		// path, with the same decision as the route.
		LimitGroups: limitgroups.NewReach(cfg.authorizer).CheckLimitGroupReach,
		Managers:    newGateManagers(cfg, grants),
		Fresh:       fresh,
		Now:         cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("gate config service: %w", err)
	}

	return svc, nil
}

// gatesPort returns svc as the port of the server API, and a nil port for a
// nil service: a typed nil in the interface would mount the routes.
//
//nolint:ireturn // The server API takes the port, and nil must stay an untyped nil.
func gatesPort(svc *gate.ConfigService) serverapi.GateConfig {
	if svc == nil {
		return nil
	}

	return svc
}

// ApprovalDirectories holds the approver lookups for gate.ConfigServiceConfig.
type ApprovalDirectories struct {
	Groups gate.ApproverDirectory
	Users  gate.UserResolver
}

// NewApprovalDirectories pairs a group directory with user lookups against the
// principal store. A nil store refuses user lookups.
func NewApprovalDirectories(groups gate.ApproverDirectory, store principal.Store) ApprovalDirectories {
	return ApprovalDirectories{Groups: groups, Users: userDirectory{principals: store}}
}

// userDirectory resolves a subject to its principal without creating a user.
type userDirectory struct {
	principals principal.Store
}

// ResolveUser implements gate.UserResolver. Disabled principals and agents
// cannot approve. Only a person can satisfy a fresh sign-in requirement.
func (d userDirectory) ResolveUser(ctx context.Context, name string) (gate.UserRef, error) {
	if d.principals == nil {
		return gate.UserRef{}, fmt.Errorf("%w: %w", gate.ErrUnavailable, errNoPrincipalStore)
	}

	p, err := d.principals.GetPrincipalBySubject(ctx, name)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return gate.UserRef{}, fmt.Errorf("%w: approver", gate.ErrNotFound)
	case err != nil:
		return gate.UserRef{}, fmt.Errorf("read the approver: %w", err)
	case p.ID == "" || p.Subject != name:
		// Defense in depth: the gate refuses an answer with no ID or another
		// name too. This check stays so that it does not rely on
		// ConfigService.resolveUser.
		return gate.UserRef{}, fmt.Errorf("%w: inconsistent approver identity", gate.ErrUnavailable)
	case !p.DisabledAt.IsZero() || p.Kind == principal.KindAgent:
		return gate.UserRef{}, fmt.Errorf("%w: ineligible approver", gate.ErrNotFound)
	case p.Kind == principal.KindPerson || p.Kind == principal.KindService || p.Kind == principal.KindWorkload:
		return gate.UserRef{ID: p.ID, Name: p.Subject, Person: p.Kind == principal.KindPerson}, nil
	default:
		return gate.UserRef{}, fmt.Errorf("%w: unknown approver kind", gate.ErrUnavailable)
	}
}

// ResolveMachine implements gate.UserResolver. Only a service principal and a
// person can approve with an access token.
func (d userDirectory) ResolveMachine(ctx context.Context, id string) (gate.UserRef, error) {
	if d.principals == nil {
		return gate.UserRef{}, fmt.Errorf("%w: %w", gate.ErrUnavailable, errNoPrincipalStore)
	}

	p, err := d.principals.GetPrincipal(ctx, id)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return gate.UserRef{}, fmt.Errorf("%w: machine", gate.ErrNotFound)
	case err != nil:
		return gate.UserRef{}, fmt.Errorf("read the machine: %w", err)
	case p.ID == "" || p.ID != id:
		// Defense in depth: the gate refuses an answer with another ID too.
		// This check stays so that it does not rely on
		// ConfigService.resolveMachines.
		return gate.UserRef{}, fmt.Errorf("%w: inconsistent machine identity", gate.ErrUnavailable)
	case !p.DisabledAt.IsZero() || (p.Kind != principal.KindPerson && p.Kind != principal.KindService):
		return gate.UserRef{}, fmt.Errorf("%w: ineligible machine", gate.ErrNotFound)
	default:
		return gate.UserRef{ID: p.ID, Name: p.Subject, Person: p.Kind == principal.KindPerson}, nil
	}
}

// groupDirectory answers the group questions of the gate configuration from
// the principal service. A server that keeps no principals has no group, so
// it refuses every group name: fail closed.
type groupDirectory struct {
	groups *principal.Service
}

var _ gate.ApproverDirectory = groupDirectory{groups: nil}

// ResolveGroup implements gate.ApproverDirectory. It finds the group that is
// called name now, and answers its ID.
func (d groupDirectory) ResolveGroup(ctx context.Context, name string) (gate.GroupRef, error) {
	none := gate.GroupRef{ID: "", Name: ""}

	if err := principal.ValidateGroupName(name); err != nil {
		return none, fmt.Errorf("%w: %w", gate.ErrInvalid, err)
	}

	if d.groups == nil {
		return none, fmt.Errorf("%w: group %q: this server keeps no groups", gate.ErrNotFound, name)
	}

	group, err := d.group(ctx, name)
	if err != nil {
		return none, err
	}

	return gate.GroupRef{ID: group.ID, Name: group.Name}, nil
}

// GroupByID implements gate.ApproverDirectory. It reads the group by its ID,
// and counts the active memberships of principals that are not disabled, and
// of those the persons.
func (d groupDirectory) GroupByID(ctx context.Context, id string) (gate.GroupRef, gate.MemberCounts, error) {
	none, noCounts := gate.GroupRef{ID: "", Name: ""}, gate.MemberCounts{Enabled: 0, Persons: 0}

	if d.groups == nil {
		return none, noCounts, fmt.Errorf("%w: group %q: this server keeps no groups", gate.ErrNotFound, id)
	}

	group, err := d.groups.GetGroup(ctx, id)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return none, noCounts, fmt.Errorf("%w: group %q", gate.ErrNotFound, id)
	case err != nil:
		return none, noCounts, fmt.Errorf("read the group %q: %w", id, err)
	default:
	}

	counts, err := d.count(ctx, group)
	if err != nil {
		return none, noCounts, err
	}

	return gate.GroupRef{ID: group.ID, Name: group.Name}, counts, nil
}

// count reads the members of group in pages and counts the active memberships
// of principals that are not disabled, and of those the persons.
func (d groupDirectory) count(ctx context.Context, group principal.Group) (gate.MemberCounts, error) {
	counts := gate.MemberCounts{Enabled: 0, Persons: 0}
	cursor := ""

	for {
		page, err := d.groups.ListMembers(ctx, group.ID, principal.PageRequest{
			Prefix: "", Cursor: cursor, Limit: principal.MaxLimit,
		})
		if err != nil {
			return gate.MemberCounts{Enabled: 0, Persons: 0},
				fmt.Errorf("list the members of group %q: %w", group.Name, err)
		}

		for i := range page.Items {
			m := &page.Items[i]
			if m.State != principal.MembershipStateActive || !m.Principal.DisabledAt.IsZero() {
				continue
			}

			counts.Enabled++

			if m.Principal.Kind == principal.KindPerson {
				counts.Persons++
			}
		}

		if page.NextCursor == "" {
			return counts, nil
		}

		cursor = page.NextCursor
	}
}

// group returns the group called name without regard to case, or
// gate.ErrNotFound. The groups are ordered by the lower-case name and the
// prefix starts the range, so the exact name is the first row of its range:
// every longer name with the same prefix sorts after it.
func (d groupDirectory) group(ctx context.Context, name string) (principal.Group, error) {
	page, err := d.groups.ListGroups(ctx, principal.PageRequest{Prefix: name, Cursor: "", Limit: 0})
	if err != nil {
		return principal.Group{}, fmt.Errorf("list groups: %w", err)
	}

	for i := range page.Items {
		if strings.EqualFold(page.Items[i].Name, name) {
			return page.Items[i], nil
		}
	}

	return principal.Group{}, fmt.Errorf("%w: group %q", gate.ErrNotFound, name)
}

// installationServices holds the services of the installation API that the
// server handler needs next to the stores and the chain.
type installationServices struct {
	gates      *gate.ConfigService
	proxyRules *jobproxysvc.Service
	gitHost    gitHostParts
	agent      *agentsvc.Service
	extras     serverExtras
}

// newInstallationServices builds the gate config, the proxy rules, the Git
// host parts, the agent service and the extras of the server handler. A
// missing optional service stays nil, and its routes stay unmounted.
func newInstallationServices(
	cfg *settings, deps installationDeps, principals *principal.Service,
) (installationServices, error) {
	var none installationServices

	gates, err := newGateConfigService(cfg, deps.services.namespaces, principals, deps.services.access)
	if err != nil {
		return none, err
	}

	proxyRules, _, err := newProxyRuleService(cfg, deps.services.namespaces)
	if err != nil {
		return none, err
	}

	gitHost, err := newGitHostParts(cfg, deps)
	if err != nil {
		return none, err
	}

	agentSvc, err := newAgentService(cfg, cfg.authorizer)
	if errors.Is(err, errAgentUnavailable) {
		// The service is nil: the agent routes stay unmounted. The log line
		// gives the reason.
		cfg.logger.Warn("the model connection routes are not mounted", slog.String("reason", err.Error()))

		err = nil
	}

	if err != nil {
		return none, err
	}

	extras, err := newServerExtras(cfg, deps, principals)
	if err != nil {
		return none, err
	}

	return installationServices{
		gates: gates, proxyRules: proxyRules, gitHost: gitHost, agent: agentSvc, extras: extras,
	}, nil
}
