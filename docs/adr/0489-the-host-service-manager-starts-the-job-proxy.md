# 489. The host service manager starts the job proxy

Status: accepted · 2027-01-01. Decided by the project owner on 1 January 2027.

Changes:

- Changes ADR 330 decision 2: the host service manager starts each proxy at the request of the coordinator.

## Context

A runner operator runs untrusted code. A runner that can change users can
become root. A proxy that runs as the runner can reach the resources of
the runner. A shared process can keep data from an earlier claim. RFC 16
and ADR 430 keep the network path separate from this choice of user.

## Decision

1. The coordinator selects a slot and controls the claim. The host service
   manager starts a fresh process for that claim. Each live slot has a
   distinct unprivileged user. The proxy runs as neither the runner nor
   the step user. The runner has no right to change users, select a service
   executable, manage arbitrary units or administer the host network.
2. On Linux, root controls the systemd units and each parent of the socket.
   Give the runner access only to the configured sockets. Limit memory and
   processes per slot. Check the release, peer identities and claim before
   the handoff. Refuse stale connections and unexpected descriptors.
3. Admit one claim per healthy slot. Fail closed when a check fails. Keep
   the isolation probe of ADR 430, the reason `network-not-isolated` and
   exit code 72. Keep Kubernetes and jobs without proxy rules unchanged.
4. Remove each child, descriptor and writable file before reuse. Test two
   concurrent slots, reuse and a crash of each process on a real host.
   Check allowed traffic, direct traffic and DNS on both sandbox types.
   Show slot health in `opendustpan doctor`. Record the claim, slot,
   release, probe result and exit reason. Keep secrets out of the log.

## Consequences

The runner operator installs extra units for these pools. Each claim pays
the cost of process startup. A developer sees the reason when no step ran.
[systemd](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)
can reuse a dynamic user ID. A new process alone cannot protect old files.
The [Linux socket manual](https://man7.org/linux/man-pages/man7/unix.7.html)
explains why the first message must identify the sender. The listener can
belong to the service manager. [GitHub](https://docs.github.com/en/actions/reference/runners/self-hosted-runners)
also limits an ephemeral runner to one job. For financial entities in
scope, [Article 21 of Regulation (EU) 2024/1774](https://eur-lex.europa.eu/eli/reg_del/2024/1774/oj/eng)
supports least privilege and accountability. It specifies no service manager.
