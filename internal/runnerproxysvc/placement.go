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

// Errors of the plan. Their text is fixed: it holds no address.
var (
	// ErrIsolation is the error for an isolation kind that the plan does not
	// know.
	ErrIsolation = errors.New("the isolation kind is not known")
	// ErrHostAddress is the error for a host-side address that the job proxy
	// must not listen on.
	ErrHostAddress = errors.New("the host-side address of the sandbox is not valid for the job proxy")
)

// Plan tells the coordinator where the job proxy of a claim runs and what the
// route of the sandbox allows. The zero Plan is the plan of a claim with no
// job proxy: the routing of its sandbox stays as it is.
type Plan struct {
	// Proxy is true when the claim has a job proxy.
	Proxy bool
	// Isolation is the isolation kind of the claim.
	Isolation Isolation
	// ProxiesPerClaim is the number of job proxies of the claim: one, or zero
	// when Proxy is false.
	ProxiesPerClaim int
	// OnHost is true when the job proxy runs on the host, outside the sandbox
	// (firecracker and gvisor). It is false when the proxy of the claim runs
	// in the place of the claim (kubernetes and process).
	OnHost bool
	// Listen is the address that the job proxy listens on. Its port is 0: the
	// coordinator picks the port when it binds, then it tells the sandbox the
	// bound address. It is never an unspecified address.
	Listen netip.AddrPort
	// RouteOnly is the one address that the route of the sandbox allows. It is
	// the address of the job proxy, without a port. The coordinator does not
	// set a route: a sandbox adapter that sets the route reads this field.
	RouteOnly netip.Addr
	// DropOther is true when each other packet of the sandbox must drop, DNS
	// packets included. The coordinator does not drop a packet: a sandbox
	// adapter that sets the route reads this field and keeps the drop in
	// place while the proxy stops or restarts. No adapter reads it yet.
	DropOther bool
}

// PlanStart returns the plan for a claim. A claim whose assignment has no
// proxy rules gets the zero Plan, whatever the isolation kind. For a claim
// with proxy rules, hostAddr is the address of the host on the network of the
// sandbox. Firecracker and gvisor need it: the job proxy listens on it. The
// other kinds ignore it.
func PlanStart(a *protocol.ProxyAssignment, iso Isolation, hostAddr netip.Addr) (Plan, error) {
	if !Needed(a) {
		return Plan{
			Proxy: false, Isolation: "", ProxiesPerClaim: 0, OnHost: false,
			Listen: netip.AddrPort{}, RouteOnly: netip.Addr{}, DropOther: false,
		}, nil
	}

	switch iso {
	case IsolationFirecracker, IsolationGVisor:
		// Defense in depth: the coordinator picks the address; this check stays
		// so that a bad address cannot open the proxy to each interface of the
		// host and to the sandboxes of other claims. It does not rely on the
		// coordinator or on the packet rules of the sandbox.
		if !hostAddr.IsValid() || hostAddr.IsUnspecified() || hostAddr.IsMulticast() || hostAddr.Is4In6() {
			return Plan{}, ErrHostAddress
		}

		return hostPlan(iso, hostAddr), nil
	case IsolationKubernetes, IsolationProcess:
		// The proxy of the claim listens on the loopback address of the
		// claim: the pod or the namespaces of the process.
		return hostPlan(iso, netip.AddrFrom4([4]byte{127, 0, 0, 1})), nil
	default:
		return Plan{}, ErrIsolation
	}
}

// hostPlan builds the plan for a job proxy that listens on addr.
func hostPlan(iso Isolation, addr netip.Addr) Plan {
	return Plan{
		Proxy: true, Isolation: iso, ProxiesPerClaim: 1,
		OnHost: iso == IsolationFirecracker || iso == IsolationGVisor,
		Listen: netip.AddrPortFrom(addr, 0), RouteOnly: addr, DropOther: true,
	}
}
