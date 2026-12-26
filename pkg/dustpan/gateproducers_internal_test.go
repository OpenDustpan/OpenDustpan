package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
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
