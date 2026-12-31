package dustpan

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/installation"
)

// TestGateProducersReadThePlans proves that a server that keeps the plans of its jobs
// gives the gates the facts of the plan, and that a server with no blob store starts
// with no such producer.
func TestGateProducersReadThePlans(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)

	producers, err := gateProducers(env.cfg, env.svc.namespaces)
	if err != nil || len(producers) != 0 {
		t.Fatalf("gateProducers(no blob store) = %v, %v, want none", producers, err)
	}

	setArtifactBlobStore(t, env.cfg)

	producers, err = gateProducers(env.cfg, env.svc.namespaces)
	if err != nil || len(producers) != 1 || producers[0].Group() != gate.GroupPlan {
		t.Fatalf("gateProducers = %v, %v, want the producer of the plan facts", producers, err)
	}

	wireGateService(t, &env)
}

// TestGateServiceHasTheProducers proves that the gate service of the server gets the
// producers, and that they read the plans of each tool.
func TestGateServiceHasTheProducers(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	setArtifactBlobStore(t, env.cfg)

	env.cfg.installationKind = installation.KindDev

	store, ok := env.cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no gates")
	}

	parts, err := gateServiceParts(env.cfg, env.svc.namespaces, store, env.cfg.authorizer)
	if err != nil || len(parts.Producers) != 1 || parts.Producers[0].Group() != gate.GroupPlan {
		t.Fatalf("gateServiceParts = %v, %v, want the producer of the plan facts", parts.Producers, err)
	}

	readers := planReaders()
	tools := make([]string, 0, len(readers))

	for _, r := range readers {
		tools = append(tools, r.Tool())
	}

	if want := []string{"opentofu", "pulumi"}; !slices.Equal(tools, want) {
		t.Errorf("tools of planReaders() = %v, want %v", tools, want)
	}
}
