package gate_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

func TestStarterPacks(t *testing.T) {
	t.Parallel()
	packs, err := gate.StarterPacks()
	if err != nil || len(packs) != 1 {
		t.Fatalf("StarterPacks: %d packs, %v", len(packs), err)
	}
	p := packs[0]
	if p.ID != "change-plan" || p.Version != 1 || p.Framework != "designed against SOC 2 CC8.1" ||
		p.File.Gate.Mode != gate.ModeEvaluate {
		t.Fatal("unexpected starter pack")
	}
	if err := gate.RunTestFile(t.Context(), cedargo.New(), p.File); err != nil {
		t.Fatal(err)
	}
}

func TestStarterPackRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*gate.StarterPack){
		"mode":      func(p *gate.StarterPack) { p.File.Gate.Mode = gate.ModeEnforce },
		"claim":     func(p *gate.StarterPack) { p.Framework += " compliant" },
		"wording":   func(p *gate.StarterPack) { p.Framework = "SOC 2 CC8.1" },
		"message":   func(p *gate.StarterPack) { p.File.Gate.Message = "certified" },
		"missing":   func(p *gate.StarterPack) { p.File.Cases = nil },
		"version":   func(p *gate.StarterPack) { p.Version = 0 },
		"id":        func(p *gate.StarterPack) { p.ID = "other" },
		"gate":      func(p *gate.StarterPack) { p.File.Gate.ID = "another-gate" },
		"condition": func(p *gate.StarterPack) { p.File.Gate.Condition = "false" },
		"unless":    func(p *gate.StarterPack) { p.File.Gate.Unless = "true" },
		"outcome":   func(p *gate.StarterPack) { p.File.Gate.Outcome = gate.OutcomeWarn },
		"point":     func(p *gate.StarterPack) { p.File.Gate.DecisionPoint = gate.PointStateWrite },
		"error":     func(p *gate.StarterPack) { p.File.Gate.OnError = gate.OnErrorSkip },
		"final":     func(p *gate.StarterPack) { p.File.Gate.Final = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			packs, err := gate.StarterPacks()
			if err != nil {
				t.Fatal(err)
			}
			change(&packs[0])
			if !errors.Is(packs[0].Validate(), gate.ErrInvalid) {
				t.Fatal("accepted a changed pack")
			}
		})
	}
}

func TestRunTestFileRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*gate.TestFile){
		"no cases":         func(f *gate.TestFile) { f.Cases = nil },
		"syntax":           func(f *gate.TestFile) { f.Gate.Condition = "(" },
		"schema":           func(f *gate.TestFile) { f.Cases[1].Facts.Schema.Major++ },
		"missing match":    func(f *gate.TestFile) { f.Cases[1].Match = true },
		"unexpected match": func(f *gate.TestFile) { f.Cases[0].Match = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			packs, err := gate.StarterPacks()
			if err != nil {
				t.Fatal(err)
			}
			f := &packs[0].File
			change(f)
			if !errors.Is(gate.RunTestFile(t.Context(), cedargo.New(), *f), gate.ErrInvalid) {
				t.Fatal("accepted an invalid test file")
			}
		})
	}
}
