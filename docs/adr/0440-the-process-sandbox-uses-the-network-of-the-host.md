# 440. The sandbox `process` uses the network of the host, and the operator names it

Status: accepted · 2026-12-22. Records a decision of the project owner of 22 December 2026 on the network of the isolation `process`.

Changes:

- Changes ADR 137 decision 2: the isolation `process` has no network namespace.
- Changes ADR 137 decision 6: a sandbox of the isolation `process` gets no network namespace. It uses the network of the host, and only when the operator names it. The decision does not change for `gvisor` and `firecracker`.

## Context

ADR 137 decision 6 gives each sandbox its own network namespace, with a NAT
of the coordinator to the network of the host. A NAT needs an administrator
capability on the network of the host. The sandbox `process` runs as an
ordinary user, and the runner refuses to start it as root. So the runner
cannot make the NAT for it.

The sandbox `process` has no kernel boundary. It is for tests and for a
developer machine (ADR 137 decision 2).

The project owner agreed on 22 December 2026 to this: "Let the runner's
simple mode use the machine's network when the operator asks for it."

## Decision

1. **The network of the host.** A sandbox of the isolation `process` uses
   the network of the host. It gets no network namespace. Its other
   namespaces and its seccomp filter stay as ADR 137 decision 2 says.
2. **The operator names it.** The operator gives `--network host` at the
   join. There is no default. A join with the isolation `process` and no
   `--network host` fails before the runner reads the join token. The error
   says what a step can reach, and gives the full command to copy.
3. **A warning at each start.** The runner logs a warning at each start. It
   says that a step can reach the services on localhost and the metadata
   address 169.254.169.254 of a cloud machine.
4. **The other isolations.** The isolations `gvisor` and `firecracker` keep
   their own network, as ADR 137 decision 6 and ADR 430 say. The runner
   refuses `--network host` for them.
5. **Proxy rules.** A claim with proxy rules never runs on `process`. This
   rule does not change.

## Consequences

- A person with one Linux machine needs no root and no network setup for the
  first run.
- A step on `process` can reach each service that listens on localhost of
  the machine, each host of its local network, and the metadata service of a
  cloud machine. The metadata service can give the credentials of the
  machine to the step.
- The guide tells people on a cloud machine about this. gVisor alone does not
  stop this. Block the address on the machine, or give the machine no cloud
  role.
- An egress limit of a pool cannot hold on `process`. The server has no such
  limit today. The change that adds it also refuses a pool that has the limit
  and lists `process`, and never gives a job of such a pool to a runner with
  the isolation `process`.
- The API names the network of each runner, so an administrator of a pool sees
  which runners use the network of their host.
- A step can also reach an abstract Unix socket of the host, because these
  sockets belong to the network namespace. The file system of the sandbox
  does not hide them.

## Alternatives

- A network in user space, such as slirp4netns or pasta: one more external
  program to install and to trust, for a sandbox that is for tests. It can
  come later as another value of `--network`.
- A default of `host`: the operator would not see the risk.
