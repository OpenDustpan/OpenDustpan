package gatepack_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/gatepack"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

func TestStarterPacks(t *testing.T) {
	t.Parallel()
	packs, err := gatepack.List()
	if err != nil || len(packs) != 1 {
		t.Fatalf("List: %d packs, %v", len(packs), err)
	}
	p := packs[0]
	if p.ID != "change-plan" || p.Version != 1 || p.Framework != "designed against SOC 2 CC8.1" ||
		p.File.Gate.Mode != gate.ModeEvaluate {
		t.Fatal("unexpected starter pack")
	}
	if err := gate.RunTestFile(t.Context(), cedargo.New(), p.File.Gate, p.File.All); err != nil {
		t.Fatal(err)
	}
}

// TestStarterPacksHoldAnUnknownChange proves that no gate of a pack lets a change pass
// because the server does not know facts.
func TestStarterPacksHoldAnUnknownChange(t *testing.T) {
	t.Parallel()

	packs, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}

	for i := range packs {
		g := &packs[i].File.Gate
		schema := gate.Schema{
			Version: gate.SchemaVersion{Subject: string(g.DecisionPoint), Major: 1, Minor: 0}, PathSets: nil,
		}
		p := gate.Policy{
			ID: g.PolicyID(), Version: 1, Kind: gate.PolicyGate, Point: g.DecisionPoint, Condition: g.Condition,
			Unless: g.Unless, Text: "",
		}

		groups, err := cedargo.New().NeededGroups(t.Context(), schema, p)
		if err != nil || len(groups) != 0 {
			t.Errorf("pack %s: NeededGroups() = %v, %v, want none", packs[i].ID, groups, err)
		}
	}
}

func TestStarterPackRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*gatepack.Pack){
		"mode":      func(p *gatepack.Pack) { p.File.Gate.Mode = gate.ModeEnforce },
		"claim":     func(p *gatepack.Pack) { p.Framework += " compliant" },
		"wording":   func(p *gatepack.Pack) { p.Framework = "SOC 2 CC8.1" },
		"message":   func(p *gatepack.Pack) { p.File.Gate.Message = "certified" },
		"missing":   func(p *gatepack.Pack) { p.File.Cases = nil },
		"version":   func(p *gatepack.Pack) { p.Version = 0 },
		"id":        func(p *gatepack.Pack) { p.ID = "other" },
		"gate":      func(p *gatepack.Pack) { p.File.Gate.ID = "another-gate" },
		"condition": func(p *gatepack.Pack) { p.File.Gate.Condition = "false" },
		"unless":    func(p *gatepack.Pack) { p.File.Gate.Unless = "true" },
		"outcome":   func(p *gatepack.Pack) { p.File.Gate.Outcome = gate.OutcomeWarn },
		"point":     func(p *gatepack.Pack) { p.File.Gate.DecisionPoint = gate.PointStateWrite },
		"error":     func(p *gatepack.Pack) { p.File.Gate.OnError = gate.OnErrorSkip },
		"final":     func(p *gatepack.Pack) { p.File.Gate.Final = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			packs, err := gatepack.List()
			if err != nil {
				t.Fatal(err)
			}
			change(&packs[0])
			if !errors.Is(packs[0].Validate(), gate.ErrInvalid) {
				t.Fatal("accepted a changed pack")
			}
			// The install checks the pack without the check of List.
			if g, err := packs[0].GateAt(gate.NamespaceScope("acme")); !errors.Is(err, gate.ErrInvalid) || g.ID != "" {
				t.Fatal("made a gate from a changed pack")
			}
		})
	}
}

func TestFindAndGateAt(t *testing.T) {
	t.Parallel()
	if _, err := gatepack.Find("other"); !errors.Is(err, gatepack.ErrNotFound) {
		t.Fatalf("Find(other) = %v, want ErrNotFound", err)
	}
	p, err := gatepack.Find("change-plan")
	if err != nil {
		t.Fatalf("Find(change-plan) = %v", err)
	}
	scope := gate.NamespaceScope("acme")
	g, err := p.GateAt(scope)
	if err != nil || g.Scope != scope || g.Mode != gate.ModeEvaluate || !p.File.Gate.Scope.IsZero() {
		t.Fatalf("GateAt() = %+v, %v, want the gate at the scope and the pack unchanged", g, err)
	}
}

func TestRunTestFileRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*gatepack.Pack){
		"no cases":         func(f *gatepack.Pack) { f.File.Cases = nil },
		"syntax":           func(f *gatepack.Pack) { f.File.Gate.Condition = "(" },
		"schema":           func(f *gatepack.Pack) { f.File.Cases[1].Facts.Schema.Major++ },
		"missing match":    func(f *gatepack.Pack) { f.File.Cases[1].Match = true },
		"unexpected match": func(f *gatepack.Pack) { f.File.Cases[0].Match = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			packs, err := gatepack.List()
			if err != nil {
				t.Fatal(err)
			}
			f := &packs[0]
			change(f)
			if !errors.Is(gate.RunTestFile(t.Context(), cedargo.New(), f.File.Gate, f.File.All), gate.ErrInvalid) {
				t.Fatal("accepted an invalid test file")
			}
		})
	}
}

func TestPackCopies(t *testing.T) {
	t.Parallel()
	first, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}
	second, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}
	first[0].ID = "other"
	first[0].File.Gate.Mode = gate.ModeEnforce
	first[0].File.Cases[0].Facts.Plan.Available = true
	if second[0].ID != "change-plan" || second[0].File.Gate.Mode != gate.ModeEvaluate ||
		second[0].File.Cases[0].Facts.Plan.Available {
		t.Fatal("two catalog reads share mutable data")
	}
}

// recordingEngine retains each document to detect reuse across evaluations.
type recordingEngine struct {
	gate.Engine

	documents []*gate.Facts
}

func (e *recordingEngine) Evaluate(
	ctx context.Context,
	policies gate.PolicySet,
	requests []gate.Request,
) ([]gate.Answer, error) {
	for i := range requests {
		e.documents = append(e.documents, requests[i].Facts)
	}
	return e.Engine.Evaluate(ctx, policies, requests)
}

func TestRunTestFileCopies(t *testing.T) {
	t.Parallel()
	packs, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}
	file := &packs[0].File
	e := &recordingEngine{Engine: cedargo.New(), documents: nil}
	if runErr := gate.RunTestFile(t.Context(), e, file.Gate, file.All); runErr != nil {
		t.Fatal(runErr)
	}
	if len(e.documents) != 2 || e.documents[0] == nil || e.documents[1] == nil || e.documents[0].Plan.Available ||
		!e.documents[1].Plan.Available {
		t.Fatal("the engine did not get independent facts")
	}
	e.documents[0].Plan.Available = true
	if file.Cases[0].Facts.Plan.Available {
		t.Fatal("the engine received the stored case")
	}
}

func TestRunTestFileMissingInputs(t *testing.T) {
	t.Parallel()
	packs, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}
	file := &packs[0].File
	if !errors.Is(gate.RunTestFile(t.Context(), nil, file.Gate, file.All), gate.ErrInvalid) {
		t.Fatal("accepted a missing engine")
	}
	if !errors.Is(gate.RunTestFile(t.Context(), cedargo.New(), file.Gate, nil), gate.ErrInvalid) {
		t.Fatal("accepted a missing case source")
	}
}

// TestStarterPacksHoldForEachSource proves that no gate of a starter pack lets a
// job through because of where the job comes from: each case keeps its match for
// each source kind, also for the start of a run trigger.
func TestStarterPacksHoldForEachSource(t *testing.T) {
	t.Parallel()

	packs, err := gatepack.List()
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range packs {
		for _, kind := range []gate.SourceKind{
			gate.SourceAPI, gate.SourceCLI, gate.SourceForge, gate.SourceSelfService, gate.SourceAgent,
			gate.SourceSchedule, gate.SourceTrigger,
		} {
			for i := range p.File.Cases {
				p.File.Cases[i].Facts.Source.Kind = kind
			}

			if err := gate.RunTestFile(t.Context(), cedargo.New(), p.File.Gate, p.File.All); err != nil {
				t.Errorf("pack %s, source %s: %v", p.ID, kind, err)
			}
		}
	}
}
