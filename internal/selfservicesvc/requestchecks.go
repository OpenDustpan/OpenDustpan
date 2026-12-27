package selfservicesvc

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// check runs the checks of the document that need no store, and returns a
// *selfservice.CheckError with each failure.
func (w *submit) check() error {
	b := &w.version.Blueprint

	failures := append(w.versionFailures(), w.toolFailures()...)
	failures = append(failures, unsupportedRules(b)...)

	answers := selfservice.CheckAnswers(b, w.doc)
	failures = append(failures, answers...)

	// The options read the answers, so they need answers of the right type.
	if len(answers) == 0 {
		choices, err := choiceFailures(b, w.doc)
		if err != nil {
			return err
		}

		failures = append(failures, choices...)
	}

	return submitFailure(failures)
}

func submitFailure(failures []selfservice.Failure) error {
	if len(failures) == 0 {
		return nil
	}

	return &selfservice.CheckError{Point: selfservice.PointSubmit, Failures: failures}
}

// versionFailures checks that the version still takes this submit. A request
// that pins a retired version keeps it, and a destroy never needs a new version.
func (w *submit) versionFailures() []selfservice.Failure {
	keeps := w.applied != nil && w.applied.BlueprintVersion == w.version.Number
	if !w.version.Retired || keeps || w.op == selfservice.OperationDestroy {
		return nil
	}

	return []selfservice.Failure{{
		Input: "", Code: selfservice.FailureRetired,
		Message: fmt.Sprintf("Version %d of the blueprint %s is retired. Use another version.",
			w.version.Number, w.version.Blueprint.Name),
	}}
}

// toolFailures checks that a new version keeps the tool of the unit. A unit has
// one tool for its whole life.
func (w *submit) toolFailures() []selfservice.Failure {
	unit := w.stored.Unit
	if !unit.IsUnit() || unit.Tool() == w.version.Blueprint.Tool {
		return nil
	}

	return []selfservice.Failure{{
		Input: "", Code: selfservice.FailureTool,
		Message: fmt.Sprintf("The unit is of the tool %s, and version %d of the blueprint %s is for %s."+
			" Use a version for %s.", unit.Tool(), w.version.Number, w.version.Blueprint.Name,
			w.version.Blueprint.Tool, unit.Tool()),
	}}
}

// unsupportedRules returns one failure for each rule of b that the server cannot
// check. An expression computes values and never decides whether a change goes
// on, so the server runs no rule that is an expression. It also cannot read the
// outputs of other units for a choice. The submit fails closed: a rule that the
// server skips would let a change pass that the blueprint refuses.
func unsupportedRules(b *selfservice.Blueprint) []selfservice.Failure {
	var out []selfservice.Failure

	add := func(input, what string) {
		out = append(out, selfservice.Failure{
			Input: input, Code: selfservice.FailureRuleUnsupported,
			Message: "This server cannot check " + what + " of the blueprint. Use a version without it.",
		})
	}

	for i := range b.Inputs {
		in := &b.Inputs[i]

		if len(in.Validate) > 0 {
			add(in.Name, "the validation rules of this input")
		}

		if in.Choice != nil && in.Choice.Source != nil {
			add(in.Name, "a choice from the outputs of other units")
		}
	}

	if len(b.Policy) > 0 {
		add("", "the policy rules")
	}

	if slices.ContainsFunc(b.Quotas, func(r selfservice.QuotaRule) bool { return r.Kind == quota.KindExpr }) {
		add("", "a quota rule with an expression")
	}

	return out
}

// choiceFailures checks each answer to a choice with a fixed list of values.
func choiceFailures(b *selfservice.Blueprint, d *selfservice.Document) ([]selfservice.Failure, error) {
	var out []selfservice.Failure

	for i := range b.Inputs {
		in := &b.Inputs[i]

		answer, given := d.Inputs[in.Name]
		if !given {
			answer = in.Default
		}

		if in.Choice == nil || in.Choice.Source != nil || len(answer) == 0 {
			continue
		}

		got, err := selfservice.CheckAnswer(in, answer, selfservice.Options(in, d.Inputs, nil, ""))
		if err != nil {
			return nil, fmt.Errorf("check the choice of %s: %w", in.Name, err)
		}

		out = append(out, got...)
	}

	return out, nil
}

// homeOf returns the home of the first submit: the one of the document, or the
// default of the blueprint. It returns selfservice.ErrInvalid for a home that
// the blueprint does not allow.
func homeOf(b *selfservice.Blueprint, given *selfservice.Home) (selfservice.Home, error) {
	home := selfservice.Home{Kind: b.Delivery.Default, Connection: "", Repository: "", Ref: "", Delivery: ""}
	if given != nil {
		home = *given
	}

	// The default home can be git, and only the document names the repository.
	if err := home.Validate(); err != nil {
		return selfservice.Home{}, fmt.Errorf("home of the request: %w", err)
	}

	if !slices.Contains(b.Delivery.Homes, home.Kind) {
		return selfservice.Home{}, fmt.Errorf("%w: the blueprint %s does not allow the home %q",
			selfservice.ErrInvalid, b.Name, home.Kind)
	}

	if home.Kind != selfservice.HomeGit {
		return home, nil
	}

	if home.Delivery == "" {
		home.Delivery = job.DeliveryReviewRequest
	}

	if err := checkGitHome(b, &home); err != nil {
		return selfservice.Home{}, err
	}

	return home, nil
}

// checkGitHome checks home against the git limits of b. With no list of
// deliveries, a request can use a review request only.
func checkGitHome(b *selfservice.Blueprint, home *selfservice.Home) error {
	deliveries := []job.Delivery{job.DeliveryReviewRequest}

	var repositories []string

	if git := b.Delivery.Git; git != nil {
		repositories = git.Repositories
		if len(git.Deliveries) > 0 {
			deliveries = git.Deliveries
		}
	}

	switch {
	case !slices.Contains(deliveries, home.Delivery):
		return fmt.Errorf("%w: the blueprint %s does not allow the delivery %q",
			selfservice.ErrInvalid, b.Name, home.Delivery)
	case len(repositories) > 0 && !slices.Contains(repositories, home.Repository):
		return fmt.Errorf("%w: the blueprint %s does not allow the repository %q",
			selfservice.ErrInvalid, b.Name, home.Repository)
	default:
		return nil
	}
}

// unitName computes the name of the unit of a first submit, which build then
// checks. A later submit keeps the stored name.
func (w *submit) unitName(ctx context.Context, groups []string) (string, error) {
	b := &w.version.Blueprint

	if string(b.ExprVersion) != w.svc.cfg.Evaluator.Version() {
		if err := w.svc.cfg.Evaluator.Compile(b.UnitName, selfservice.ResultString); err != nil {
			return "", submitFailure([]selfservice.Failure{{
				Input: "", Code: selfservice.FailureExprVersion,
				Message: "The unit name of the blueprint does not compile on this server. Publish a new version.",
			}})
		}
	}

	answers, err := selfservice.AnswerValues(b, w.doc)
	if err != nil {
		return "", fmt.Errorf("answers for the unit name: %w", err)
	}

	name, err := w.svc.cfg.Evaluator.String(ctx, b.UnitName, &selfservice.Env{
		Value: nil, Inputs: answers, Usage: nil, Input: nil,
		Request: selfservice.RequestEnv{
			Requester: selfservice.Requester{
				Subject: w.actor.Principal.Subject, Agent: string(w.actor.Agent), Groups: groups,
			},
			Namespace: w.doc.Namespace.String(), Name: w.doc.Name,
		},
	})

	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("compute the unit name: %w", ctx.Err())
	case err != nil:
		return "", submitFailure([]selfservice.Failure{{
			Input: "", Code: selfservice.FailureRuleFailed,
			Message: "The server cannot compute the unit name of the blueprint from these answers.",
		}})
	default:
	}

	return name, nil
}

// checkUnitName refuses a name that no unit reference can have, that the tool
// refuses or that a unit has.
func (w *submit) checkUnitName(ctx context.Context, name string) error {
	tool := w.version.Blueprint.Tool

	// Defense in depth: the adapter of the tool checks the name too. This check
	// stays so that a name with a path or a control character never gets there.
	_, err := identity.UnitObject(tool, w.doc.Namespace, name)
	if err == nil {
		err = w.svc.cfg.UnitNames.CheckNew(ctx, tool, w.doc.Namespace, name, w.stored.Unit)
	} else {
		err = fmt.Errorf("%w: %w", selfservice.ErrUnitName, err)
	}

	if errors.Is(err, selfservice.ErrUnitName) {
		return submitFailure([]selfservice.Failure{{
			Input: "", Code: selfservice.FailureUnitName,
			Message: fmt.Sprintf("The unit name %q is not valid or is in use. Change the name of the request.", name),
		}})
	}

	if err != nil {
		return fmt.Errorf("check the unit name: %w", err)
	}

	return nil
}

// quotaFailures returns one failure for each limit that the submit would pass.
func quotaFailures(e *quota.ExceededError) error {
	failures := make([]selfservice.Failure, 0, len(e.Exceeded))
	for _, x := range e.Exceeded {
		failures = append(failures, selfservice.Failure{
			Input: "", Code: selfservice.FailureQuota,
			Message: fmt.Sprintf("The quota %s of %s allows %d, and %d are in use.",
				x.Key.Kind, x.Key.Scope, x.Max, x.Used),
		})
	}

	return submitFailure(failures)
}
