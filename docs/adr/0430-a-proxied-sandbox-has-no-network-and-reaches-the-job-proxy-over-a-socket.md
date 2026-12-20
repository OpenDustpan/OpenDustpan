# 430. A proxied sandbox has no network and reaches the job proxy over a socket

Status: accepted · 2026-12-19. Records decisions of the project owner of 19 December 2026 on the open questions of the OpenSpec change `job-proxy-sandbox-isolation`. Decision 1 is tentative: the owner may replace it with a better design

Changes:

- Changes ADR 330 decision 2: on `firecracker` and `gvisor`, the sandbox of a claim with proxy rules has no network. A mounted Unix socket or a vsock port carries the proxy traffic. The one route and the drop of each other packet do not apply now. The isolation probe stays.
- Changes ADR 137 decision 6: a sandbox of a claim with proxy rules gets only the loopback network interface. It gets no route to the host network.
- Changes ADR 137 decision 4: a Firecracker microVM boots an upstream longterm kernel with the recommended guest configuration of Firecracker. CI builds it, and each runner release ships it.
- Changes ADR 272 decision 4: two packages in `pkg/` that only the runner uses carry no stability promise.

## Context

ADR 330 decision 2 says: "The network namespace of the sandbox gets one
route, to the address of the job proxy. The coordinator drops each other
packet of the sandbox, DNS included." Version 2 of the OpenSpec change
`job-proxy-sandbox-isolation` proposed a drop table of nftables on the host
end of the link of the sandbox. That table needs `CAP_NET_ADMIN` in the
network namespace of the host, not only in the namespace of the sandbox.
The change asked the owner three questions: the drop mechanism and its
right (Q1), the export of the route package and the coordinator to `pkg/`
(Q2), and the kernel of Firecracker (Q3).

The project owner answered on 19 December 2026, in a voice call.

On Q1, the PM proposed a sandbox with no network, and a Unix socket that
carries the proxy traffic. The owner said: "I think we can start off
building it that way." The owner added:

```text
"Let's say that's like a the tentative idea. But I mean, if we come up
with a better idea, I'm open to hearing it."
```

```text
"I mean, obviously, they can't communicate over the Unix socket. The Unix
socket is just for carrying the proxy traffic."
```

On Q2, the export to `pkg/`: "Sure, but keep it narrow." And: "I guess we
can also document that this is not intended to be integrated with
directly, but something along those lines."

On Q3, an upstream longterm kernel that CI builds: "Okay, sounds good to
me." The owner does not want to maintain kernels by hand.

## Decision

1. **No network in a proxied sandbox (owner, 2026-12-19, tentative).** For
   a claim of a unit with proxy rules:
   - `gvisor`: the sandbox runs with networking off. It has loopback only.
     The coordinator mounts one Unix socket into the sandbox. The socket
     carries the proxy traffic to the job proxy on the host.
   - `firecracker`: the microVM has no network card. A vsock port carries
     the proxy traffic to the job proxy on the host, in the same way.
   - In the sandbox, a forwarder listens on a loopback TCP address. It
     sends each connection over the socket or the vsock port to the job
     proxy. The proxy variables of the tool steps name that loopback
     address. The tools speak HTTP and CONNECT to it, as to any proxy. The
     socket carries only the proxy traffic.
   - The runner needs no `CAP_NET_ADMIN` on the host for this path. It sets
     no route and no drop table.
2. **The isolation probe stays (owner, 2026-11-06).** The probe of ADR 330
   decision 2 does not change. With no network, a direct connection to the
   server fails with "network is unreachable", which is a positive sign of
   a drop. Each other result fails closed with `network-not-isolated` and
   exit code 72.
3. **A narrow export for the runner only (owner, 2026-12-19).** The parts
   that the `dustpan-runner` repository calls move to `pkg/`, and only
   those parts. The path says that they are for the runner only. Each
   package has a doc comment that says: the package is for the runner of
   OpenDustpan only, it is not for direct integration, and it can change in
   any release without notice. The SDK surface check still lists the
   packages, so each change shows in the diff of a pull request. They are
   not frozen like the other SDK packages of ADR 272 decision 4.
4. **The Firecracker kernel (owner, 2026-12-19).** The microVM boots an
   upstream longterm kernel of kernel.org, built with the recommended guest
   configuration of Firecracker. CI builds it from a pinned release with its
   checksum. Each runner release ships the kernel that its CI built. Nobody
   patches or builds a kernel by hand.

## Consequences

- ADR 330, ADR 137 and ADR 272 get a "Changed by" item for this ADR.
- The OpenSpec change `job-proxy-sandbox-isolation` version 3 replaces the
  route, the drop table and the right `CAP_NET_ADMIN` with this design.
- A unit with no proxy rules keeps the network of ADR 137 decision 6
  (ADR 353: the default keeps today's behavior).
- `kubernetes` and `process` do not change.
- If a later design is better, a new ADR replaces decision 1.
