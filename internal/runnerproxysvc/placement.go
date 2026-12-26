package runnerproxysvc

import (
	"errors"
	"net/netip"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Isolation is the isolation kind of a claim. The values are the values of
// the isolation kinds of a runner pool.
type Isolation string

// The isolation kinds.
const (
	// IsolationKubernetes is a pod of a Kubernetes Job.
	IsolationKubernetes Isolation = "kubernetes"
	// IsolationFirecracker is a Firecracker microVM on the host.
	IsolationFirecracker Isolation = "firecracker"
	// IsolationGVisor is a container in the gVisor runtime on the host.
	IsolationGVisor Isolation = "gvisor"
	// IsolationProcess is a child process of the coordinator.
	IsolationProcess Isolation = "process"
)

// ErrIsolation is the error for an isolation kind that the plan does not know.
// Its text is fixed: it holds no input.
var ErrIsolation = errors.New("the isolation kind is not known")

// Plan tells the coordinator where the job proxy of a claim runs. The zero Plan
// is the plan of a claim with no job proxy: the network of its sandbox stays
// as it is.
type Plan struct {
	// Proxy is true when the claim has a job proxy.
	Proxy bool
	// Isolation is the isolation kind of the claim.
	Isolation Isolation
	// ProxiesPerClaim is the number of job proxies of the claim: one, or zero
	// when Proxy is false.
	ProxiesPerClaim int
	// OnHost is true when the job proxy runs on the host, outside the sandbox
	// (firecracker and gvisor). The sandbox then has no network, and the job
	// proxy listens on a Unix socket of the claim. It is false when the proxy
	// of the claim runs in the place of the claim (kubernetes and process).
	OnHost bool
	// Listen is the loopback address that the job proxy listens on when OnHost
	// is false. Its port is 0: the coordinator picks the port when it binds.
	// It is the zero value when OnHost is true: a job proxy on the host never
	// listens on a network address.
	Listen netip.AddrPort
}

// PlanStart returns the plan for a claim. A claim whose assignment has no
// proxy rules gets the zero Plan, whatever the isolation kind.
func PlanStart(a *protocol.ProxyAssignment, iso Isolation) (Plan, error) {
	if !Needed(a) {
		return Plan{Proxy: false, Isolation: "", ProxiesPerClaim: 0, OnHost: false, Listen: netip.AddrPort{}}, nil
	}

	switch iso {
	case IsolationFirecracker, IsolationGVisor:
		return Plan{Proxy: true, Isolation: iso, ProxiesPerClaim: 1, OnHost: true, Listen: netip.AddrPort{}}, nil
	case IsolationKubernetes, IsolationProcess:
		// The proxy of the claim listens on the loopback address of the
		// claim: the pod or the namespaces of the process.
		loopback := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 0)

		return Plan{Proxy: true, Isolation: iso, ProxiesPerClaim: 1, OnHost: false, Listen: loopback}, nil
	default:
		return Plan{}, ErrIsolation
	}
}
