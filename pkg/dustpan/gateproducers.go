package dustpan

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/planfacts"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/pulumiplan"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// gateProducers returns the producers of the facts of gates. A group with no
// producer here has available false in each evaluation.
func gateProducers(cfg *settings, namespaces *namespace.Service) ([]gate.Producer, error) {
	plan, err := newPlanFacts(cfg, namespaces)
	if err != nil {
		return nil, err
	}

	var out []gate.Producer

	if plan != nil {
		out = append(out, plan)
	}

	return out, nil
}

// planReaders returns the reader of the plans of each tool. The jobs API and the
// gates use the same readers, so a person and a gate see the same changes.
func planReaders() []plansummary.PlanReader {
	return []plansummary.PlanReader{tofuplan.SummaryReader{}, pulumiplan.SummaryReader{}}
}

// newPlanFacts returns the producer of the plan facts, or nil for a server that
// keeps no plans.
func newPlanFacts(cfg *settings, namespaces *namespace.Service) (*planfacts.Producer, error) {
	var svc services

	svc.namespaces = namespaces

	parts, ok, err := newJobArtifactReader(svc, cfg)
	if err != nil || !ok {
		return nil, err
	}

	p, err := planfacts.New(cfg.jobStore, parts, planReaders()...)
	if err != nil {
		return nil, fmt.Errorf("plan facts: %w", err)
	}

	return p, nil
}
