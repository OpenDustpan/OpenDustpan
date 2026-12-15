# Run the operation in a disposable Job

Construct the pod from a private validated template. Keep the session in the helper. Give the workload a PID 1 supervisor, its own temporary home and a shared emptyDir checkout. Pin images and verify the admitted identity, mounts and security settings before handoff. Reuse runner.ServiceAccountFor. No user command runs in the helper.

## Execution and failure handling

Store intent before create. Reconcile a lost response by stable claim name,
verify the admitted template and recorded UID before adoption. Bind the
verified pod to the session before sending any permission to run. Keep the
trusted handoff and session key off the shared volume. Treat all workspace
files and workload messages as untrusted. Do not mount the coordinator
identity. Set a writable HOME and USER for numeric workload identities.
Test ordinary containers with a bounded start and completion exchange.
The spike's loopback exchange supplied no authentication and cannot serve
as the production protocol.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the claim, the pod and the reason.

1. **The pod template.** The coordinator builds the pod from the unexported
   type `operationPod`. Its constructor takes the team template and refuses
   it before the create when it sets `shareProcessNamespace`, `hostNetwork`,
   `hostPID`, `hostIPC`, a `hostPath` volume, a privileged container, an
   added capability, or a volume or a mount that the design does not name.
   The design names these volumes only: the checkout `emptyDir` (helper and
   workload), the secrets `emptyDir` with `medium: Memory` and a size limit
   (workload only), the private volume of the helper (helper only) and the
   temporary home of the workload (workload only).
2. **The secrets volume.** Delivered credentials live only on the secrets
   volume. The checkout volume never holds a credential. Before the handoff,
   the helper checks that the secrets volume is in memory. If not, no
   handoff occurs, the process ends with exit code 67 and the server writes a
   denied audit entry. The credentials of a step are deleted when the step
   ends, so a later step never reads a credential of an earlier step.
3. **The shared volume.** The helper reads each result and log file through
   `os.Root` on the checkout volume, opened with no symbolic link followed.
   It refuses a symbolic link, a file with more than one hard link, a FIFO,
   a device, a socket and a file above the size limit. It reads with its own
   rights only files that pass these checks. Defense in depth: the private
   volume of the helper is not mounted in the workload, so a link to it
   cannot resolve there; the helper check stays so that a later template
   change cannot skip it.
4. **The service account.** For a preview of an untrusted ref, the
   coordinator never calls `runner.ServiceAccountFor` with an empty service
   account, so the default service account of the pool is never the
   fallback. It uses the identity of the decision of operation-preview, or
   none. Defense in depth: the coordinator checks the decision again before
   the create; it does not rely on the decision alone.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Use operation-settings and the separate dustpan-runner adapter. Keep dispatch off until operation-preview and operation-lifecycle pass.

## ADR check

See the proposal.
