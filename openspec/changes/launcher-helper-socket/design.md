## Context

The launcher has a helper client (`pkg/launcher/helper`) but no server. It never asks the session for the credentials of a step. A tool step with a profile fails in `refuseStep`. This change adds the schema of `exports.files` and the credential files of the profile. It adds the helper socket server and the peer check that ADR 134 decision 11 requires. It builds on `stepIdentity`, the step root, the per-step directory and the step-user child of `launcher-step-user`, and on the capability set `runner.StepUserCapabilities()` that `launcher-step-user` defines.

## Decisions

- One source: `protocol.CredentialsResponse` from `PathSessionCredentials`, asked once before each tool step. The token and the files come from it only.
- The files and the socket are in the per-step directory `s-<index>` of `launcher-step-user`. It has mode 0700 and the step user as owner. It is on the memory volume, never in `--work-dir`.
- `launcher-step-user` owns the step root, the per-step directory, the child `dustpan-step-child` and the grammar of its operations (lead, 2026-12-06). This change refers to them and does not define them again.
- This change uses three operations of that grammar: `mkdir <s-dir> profile`, `write <s-dir> profile <file name>` and `bind <s-dir> helper.sock`. Each child does one operation. The removal of `s-<index>` is the removal of `launcher-step-user`.
- The step user makes the helper socket and the credential files in a short-lived child with the step credential, so they get the right owner with no `fchown` and no `CAP_CHOWN`. The capability set is `runner.StepUserCapabilities()` of `launcher-step-user`.
- This change owns the helper-socket part of the child model (lead, 2026-12-06). The order is `launcher-step-user`, then this change, then `launcher-coordinator-step-user`, which builds on this change. With a step user, the launcher process never makes `profile/`, a credential file or `helper.sock`, and never removes the per-step directory. It calls no `fchown` and needs no `CAP_CHOWN`. Before the first child, the launcher calls `runner.CheckLauncherCapabilities`. A missing capability ends it with `ExitSandbox` and the shared reason text, for example `capability CAP_SETUID is missing from the effective set.`
- With no step user, no child starts, as in `launcher-step-user`. The launcher makes `profile/`, the files and the socket itself, with the same checks. It uses the removal of `launcher-step-user` and its sentinel.
- One request on each connection. The wire format is the format of the existing client: one JSON line `{"kind","host"}` in, one JSON line `{"token"}` out.
- The answer uses `launcher.OpenTofuAnswer`. The Git kind answers no token, because no protocol field carries a forge token.
- No new exit code. Start checks use `ExitUsage` and `ExitSandbox`. A failure during a step fails that step. A failed removal of the per-step directory starts no later step, as `launcher-step-user` says.

Numbered decisions (2026-12-07):

1. **Release takes a reason, in `launcher-coordinator-step-user`.** `job.Claimer.Release` gets the argument `reason job.ReleaseReason` (`give-back`, `step-user-refused`, `launcher-exit`) in `launcher-coordinator-step-user` (its decision 10), which comes after this change. Only the two refusal reasons add 1 to `job.Phase.Refusals`; `give-back` does not change the count. This change calls no `Release`: the launcher does not release a claim, and the helper denials are counts in the step end, not releases. So this change adds no reason and does not change the refusal count. A launcher that ends after a failed removal of the per-step directory ends with the exit code of `launcher-step-user`; the coordinator of `launcher-coordinator-step-user` decides from that code if it releases the claim. This change changes no caller and no fake of `Release`. (lead-approved 2026-12-07)
2. **The runner protocol stays out of `openapi.json`.** The lead option was to add the runner protocol routes, here the step end with `helperDenials`, to `internal/api/apidesc/openapi.json`. The code shows that this is wrong: the description covers only `/api/dustpan/v1` (`apidesc.Prefix`). `Operations` in internal/api/runnerapi/operations.go says that the runner protocol is outside the prefix by design, and docs/reference/api-description.md says that the description does not cover the runner protocol. ADR 210 decision 2 and ADR 264 decision 1 agree. Also, `make generate` does not write `openapi.json`; its writer is `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`. So this change does not change `openapi.json`. The field `helperDenials` and its limits are in docs/reference/runner-api.md (task 3.3). The check is that `go test ./pkg/dustpan -run TestAPIDescriptionGolden` passes with no update flag and `git diff --exit-code internal/api/apidesc/openapi.json` reports nothing. (PM option, lead to confirm)

## Structure

- NEW `pkg/launcher/run/credfiles.go`: `writeProfileFiles(files []protocol.CredentialFile, id stepIdentity, stepDir string) ([]string, error)`. It checks each name and variable, then starts one `write` child for each file, with the content on standard input. It returns the variable lines `NAME=<path>`.
- NEW `pkg/launcher/run/helpersrv.go`: an unexported type `helperServer`. Only `startHelper` makes one. It holds the listener, the expected peer UID, the server URL, the token and the denial counts. Its fields are unexported, so no caller can change the peer UID after the start.
- NEW `pkg/launcher/run/helperbind_linux.go`: starts the `bind` child, receives the listener and checks it (see "Who binds the socket").
- NEW `pkg/launcher/run/peercred_linux.go`: `peerUID(c *net.UnixConn) (uint32, error)` with `syscall.GetsockoptUcred(fd, SOL_SOCKET, SO_PEERCRED)`. Standard library only. The `run` mode is Linux only.
- `pkg/profile`: NEW `func CheckFileVariable(name string) error` with the allowlist of Q1. NEW `parseFiles` for the schema of `exports.files`. `checkExports` (pkg/profile/exports.go) and `writeProfileFiles` both call `CheckFileVariable`. Each call is a separate layer.
- (read only) `pkg/launcher/helper/helper.go`: `ValidHost`, `MaxHost` and the request shape. The server reuses `ValidHost` and does not copy it.

## The schema of `exports.files` (Q6, lead, 2026-12-06)

`exports.files` is a map from a file name to an entry. Example:

```yaml
values:
  gcp:
    key: { $secret: example-key-json }
exports:
  files:
    gcp-key.json:
      variable: GOOGLE_APPLICATION_CREDENTIALS
      content: ${ values.gcp.key }
```

- The file name matches `^[a-z0-9][a-z0-9._-]{0,62}$` and holds no `..`. The map makes each file name unique.
- `variable` is a name that `profile.CheckFileVariable` accepts. Two entries cannot name the same variable.
- `content` is exactly one reference, with the rules of a secret field of `exports.proxy`. A literal answers 400.
- An entry has exactly the keys `variable` and `content`. Any other key answers 400.
- `exports.files` holds at most `launcher.MaxCredentialFiles` entries. The save cannot know the size of a value, so the launcher checks the sizes.
- The server sends each entry as one `protocol.CredentialFile`: `Name` is the file name, `PathVariable` is `variable`, and `Content` is the value. The server fill is not in this change (Q3).

## The variable allowlist (Q1, lead, 2026-12-06)

`profile.CheckFileVariable` accepts only the names in this table. Each name holds only the path of a credential file. Each other name is refused, at the save and in the launcher. The catalog of code rules records the table with each source.

| Name | What the tool reads from the path | Source |
| --- | --- | --- |
| `AWS_SHARED_CREDENTIALS_FILE` | the AWS shared credentials file | https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html |
| `AWS_WEB_IDENTITY_TOKEN_FILE` | an OAuth 2.0 access token or an OpenID Connect ID token | https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html |
| `GOOGLE_APPLICATION_CREDENTIALS` | a credential JSON file | https://docs.cloud.google.com/docs/authentication/application-default-credentials |
| `KUBECONFIG` | a kubeconfig file | https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/ |
| `ARM_CLIENT_CERTIFICATE_PATH` | the client certificate of a service principal | https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs |
| `ARM_CLIENT_ID_FILE_PATH` | a file with the client ID | https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs |
| `ARM_CLIENT_SECRET_FILE_PATH` | a file with the client secret | https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs |
| `ARM_OIDC_TOKEN_FILE_PATH` | a file with an OpenID Connect ID token | https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs |

The launcher sets one path in each variable. For `KUBECONFIG`, that is a list of one path. The launcher refuses a `:` in `--secrets-dir`, because `:` separates the paths of `KUBECONFIG`.

A name on the list does not limit the content of its file. For example, the content of `AWS_SHARED_CREDENTIALS_FILE` can add keys such as `credential_process`. The accepted risk of `profile:write` below covers this.

Names not on the list, on purpose:

- `AWS_CONFIG_FILE`. The AWS config file also sets the endpoint and `ca_bundle`, so it is not only a credential path.
- A variable that holds a credential value, for example `AWS_SECRET_ACCESS_KEY`. A variable holds only a path (ADR 101 decision 10).

A credential file can run code. An AWS profile can name `credential_process` (https://docs.aws.amazon.com/sdkref/latest/guide/feature-process-credentials.html). A kubeconfig can name an `exec` plugin (https://kubernetes.io/docs/reference/access-authn-authz/authentication/#client-go-credential-plugins). A Google credential configuration can name an executable source (https://google.aip.dev/auth/4117). So `profile:write` gives the right to run code in the tool steps of the attached units. This is an accepted risk (lead, 2026-12-06).

## The step directory and the socket path

`launcher-step-user` defines the step root and the per-step directory. In short (lead, 2026-12-06):

- The memory volume directory (`--secrets-dir`) has mode 0711. Other users cannot list it. With a step user, the launcher checks it at the start, and ends with `ExitSandbox` and the sentinel `ErrVolumeMode` if not.
- The step root is `<volume>/steps-<26 characters>`, with mode 1733 with a step user, so that the child can make a directory in it. The 26 characters are lowercase base32 of 128 random bits from `crypto/rand`. A third UID cannot list the volume directory and cannot guess the name.
- Each step has the directory `s-<index>`, at most 6 bytes. The child makes it with mode 0700 and the step user as owner. A name that exists already fails closed with `EEXIST`.

If the names or the modes of `launcher-step-user` change, this change follows them.

The paths of a tool step:

- `<s-dir>/helper.sock`: the helper socket, mode 0600. The full path is `<volume>/steps-<26 characters>/s-<index>/helper.sock`.
- `<s-dir>/profile/`: the credential files, mode 0600, in a directory of mode 0700.

`launcher-step-user` owns the path budget. The fixed parts of the socket path are 52 bytes, and `sun_path` allows 107 bytes, so `--secrets-dir` has at most 55 bytes. `launcher.Parse` refuses a longer value with `ExitUsage` (`ErrSecretsDirLong`, `TestParseRefusesALongSecretsDir`, `TestHelperSocketPathBudget`). This change adds no budget and no length check of its own.

## Who binds the socket (lead, 2026-12-06)

- The launcher makes a socket pair. One end is the standard output of the `bind` child. It is not an `ExtraFiles` entry.
- The child opens `<s-dir>` through `os.Root` and binds `helper.sock` in it. It sets mode 0600 on the node with `fchmodat` through `os.Root`. It uses no umask. It calls `listen`.
- The child sends the listening descriptor to the launcher with `SCM_RIGHTS` over its standard output. Then it ends.
- The launcher checks the received descriptor before use: `SO_DOMAIN` is `AF_UNIX`, `SO_TYPE` is `SOCK_STREAM`, `SO_ACCEPTCONN` is 1, and `getsockname` gives the expected path. Any other value ends the launcher with `ExitSandbox`.
- `EADDRINUSE` fails the step closed. The launcher does not unlink the node and does not try again.
- The launcher accepts on the listener. It does the peer check on each connection.
- Three layers each stop a third UID alone: the mode 0700 of `<s-dir>`, the mode 0600 of the node, and the peer UID compare.

## The removal of the step directory

- At the step end, the launcher closes the listener and waits for each connection.
- The child removes `s-<index>` with the socket and the files, with the removal of `launcher-step-user`. That removal has one reason text and one sentinel, `ErrStepDirRemove`.
- A failed removal fails closed: no later step starts, as `launcher-step-user` says.
- The sweep of `launcher-namespace-sweep` runs before the removal, so no step process writes into the directory during the removal.

## Contract

```go
// pkg/launcher
const (
    MaxCredentialFiles     = 64        // Q4
    MaxCredentialFileBytes = 64 << 10  // Q4; equals stepchild.MaxWriteBytes of launcher-step-user
    MaxCredentialBytes     = 1 << 20   // Q4
    MaxHelperRequest       = 1 << 10   // Q4
    HelperReadTimeout      = 5 * time.Second // Q4
    MaxHelperConns         = 16        // Q4
)

var (
    ErrCredentialFile = errors.New("credential file is not valid")
    // ErrCredentialVar wraps profile.ErrFileVariable.
    ErrCredentialVar  = errors.New("credential variable is not valid") // Q1
    ErrHelperPeer     = errors.New("helper peer is not the step user")
    ErrHelperRequest  = errors.New("helper request is not valid")
    ErrPeerCred       = errors.New("peer credentials are not available")
)
// ErrStepDirRemove, ErrSecretsDirLong and ErrHelperSocket are sentinels of launcher-step-user. This change adds none of them.

// pkg/profile
var ErrFileVariable = errors.New("variable is not a credential file variable")
func CheckFileVariable(name string) error // wraps ErrFileVariable and ErrInvalid

// pkg/runner/protocol
type HelperDeniedReason string

const (
    HelperDeniedPeer     HelperDeniedReason = "peer"     // peer UID is not the step user
    HelperDeniedPeerCred HelperDeniedReason = "peercred" // the read of the peer credentials failed
    HelperDeniedRequest  HelperDeniedReason = "request"  // the request failed a boundary check, or the answer write failed
    HelperDeniedLimit    HelperDeniedReason = "limit"    // connection above MaxHelperConns
    HelperDeniedDeadline HelperDeniedReason = "deadline" // no full line within HelperReadTimeout
)

const MaxHelperDenialCount = 1<<31 - 1

type HelperDenial struct {
    Reason HelperDeniedReason `json:"reason"`
    Count  int64              `json:"count"`
}

// StepEnd gets one new field:
//     HelperDenials []HelperDenial `json:"helperDenials,omitempty"`

// pkg/launcher/run (unexported)
func startHelper(listener *net.UnixListener, id stepIdentity, server *url.URL, token string) (*helperServer, error)
func (s *helperServer) Close() ([]protocol.HelperDenial, error) // stops the listener, waits for each connection
```

The comments `// Q1` and `// Q4` in this Contract are references for the reader of the spec. The implementer must not copy them into code. Code comments hold no question, ADR or PR number.

- `ErrPeerCred` ends the launcher before the handoff with `ExitSandbox`. A `--secrets-dir` over 55 bytes gives `ErrSecretsDirLong` of `launcher-step-user` and `ExitUsage`.
- `ErrCredentialFile`, `ErrCredentialVar` and a `startHelper` error fail the step before its start. `startHelper` refuses an empty token.
- `ErrHelperPeer` and `ErrHelperRequest` close one connection and count one denial. The step continues.
- `ErrHelperSocket` of `launcher-step-user` covers a received descriptor that fails a check (the launcher ends with `ExitSandbox`) and `EADDRINUSE` at the bind (the step fails, with no unlink and no retry).
- `ErrStepDirRemove` of `launcher-step-user` starts no later step.
- The launcher counts each denial under its reason. A count stops at `MaxHelperDenialCount`. The step end lists each reason with a count above 0, in the order of the enum.
- The server checks `helperDenials`. It answers 400 for an unknown reason, a reason twice, more than 5 entries, a count below 1 or a count above `MaxHelperDenialCount`. A 400 writes the audit entry `runner.step.end-refused`.
- The server writes one audit entry `runner.helper.denied` with outcome denied for each step with at least one entry. The entry names each reason and its count (Q2, lead, 2026-12-06).
- A failed append of `runner.helper.denied` answers 503, and the launcher sends the step end again. The server never answers 204 before the entry is stored, so no denial is lost behind a 204.
- Profile save: `POST /profiles` and `POST /profiles/{profile}/revisions` answer 400 with the code of `ErrInvalid` for an `exports.files` entry that is not valid. The message names the file name, the key and the value.

## Layers (defense in depth)

| Layer | Input | Guard | Test of the layer | Removal test |
| --- | --- | --- | --- | --- |
| 1. Boundary allowlist | `exports.files` at the save | schema, file name pattern, `CheckFileVariable`, one reference | `TestParseExportsFiles`, `TestCheckFileVariable` | remove the call in `checkExports`: the save row `LD_PRELOAD` passes |
| 1. Boundary allowlist | `CredentialFile.Name` | `^[a-z0-9][a-z0-9._-]{0,62}$`, no `..`, unique | `TestCredentialFilesRefuseHostileNames` | remove the pattern: the row `../x` writes |
| 1. Boundary allowlist | `PathVariable` | the Q1 allowlist | `TestCredentialFilesRefuseHostileVariables` | replace the allowlist with a name pattern: the row `LD_PRELOAD` passes |
| 1. Boundary allowlist | count and size | Q4 limits | `TestCredentialFilesLimits` | remove the total check: the 1 MiB + 1 row writes |
| 1. Boundary allowlist | request line | size, `DisallowUnknownFields`, kind in {`opentofu`, `git`}, `helper.ValidHost` | `TestHelperServerRefusesHostileRequests` | remove the kind check: the row `ssh` answers |
| 1. Boundary allowlist | step end `helperDenials` | reason enum, unique, counts in range | the denial record test (1.13) | remove the enum check: the row `other` stores |
| 2. Containment | file path | the `write` operation of `launcher-step-user`: `os.Root`, `O_EXCL`, `O_NOFOLLOW` | `TestCredentialFilesStayInRoot` | replace `root.OpenFile` with `os.OpenFile`: the link row writes outside |
| 2. Containment | socket path | bind through `os.Root`; `EADDRINUSE` fails closed | `TestHelperSocketPathContained` | bind the full path: the row with a link at the per-step directory binds outside |
| 2. Containment | received listener | `SO_DOMAIN`, `SO_TYPE`, `SO_ACCEPTCONN`, `getsockname` | `TestHelperListenerChecked`; `TestReceivedListenerRefuses` of `launcher-step-user` (its decision 20 and task 2.18) | remove the `getsockname` compare: a listener on another path is used |
| 3. Smallest effect | modes and owner | 0700 `<s-dir>`, 0600 socket by `fchmodat`, 0600 files, owner from the child, `fstat` check | `TestHelperSocketModeAndOwner`, `TestCredentialFilesModeAndOwner`, `TestHelperPathStepUserOnly` | remove the `fchmodat`, or the `fstat` check: the row of that check passes |
| 3. Smallest effect | time and count | read deadline, connection cap, tool step only, close and removal at the step end | `TestHelperServerLimits`, `TestHookStepGetsNoSocket`, `TestStepDirRemovedByChild` | remove the deadline: the slow row blocks past 5 s |
| 4. Point of use | peer | `peerUID(conn) == id.uid` on each connection, before the read | `TestHelperSocketRefusesAnotherPeer`, `TestHelperPathStepUserOnly` | remove the compare: the other-UID row gets a token |
| 5. Fail closed | errors | any error closes the connection with no bytes; a `peerUID` error is a denial; each denial counted under its reason (Q2); a failed removal stops the phase | `TestHelperServerFailsClosed`, `TestStepDirRemovedByChild` | return the answer on error: the `peerUID` error row gets a token |

Each redundant check has a defense-in-depth comment. The server check of `ValidHost` stays although the client checks the host too. The `os.Root` stays although the name pattern refuses `/` and `..`. The launcher call of `CheckFileVariable` stays although the save calls it too.

## Threat model

- A process of another user on the same host connects to the socket. The mode 0700 of `<s-dir>`, the mode 0600 of the node and the peer UID compare each refuse it alone.
- A third UID that learns the step root name can make `s-<n+1>` first, or fill the tmpfs. The child then fails with `EEXIST`, and the step fails closed. This residual risk is a denial of service, not a leak (lead, 2026-12-06).
- A child sends a descriptor that is not the expected listener. The launcher check refuses it with `ExitSandbox`.
- A hostile profile sets a variable that changes the process start, for example `LD_PRELOAD`. Layer 1 (Q1) refuses it, at the save and in the launcher, because it is not on the allowlist.
- A person with `profile:write` can store a credential file that runs code. Examples are an AWS profile with `credential_process`, a kubeconfig with an `exec` plugin, and a Google configuration with an executable source. So `profile:write` gives the right to run code in the tool steps of the attached units. This is an accepted risk (lead, 2026-12-06). The guide and the catalog of code rules say so.
- A hostile profile names a file `../../launcher`. Layers 1 and 2 refuse it.
- A step places a link at `profile/` or `helper.sock` before the child writes. Layer 2 refuses it. The per-step directory is new for each step.
- A tool step asks for a token for another host. `OpenTofuAnswer` gives `{}`.
- A slow or many-connection client. Layer 3 limits it. Each refused connection counts as a denial with the reason `limit` or `deadline`.
- A process that the tool step leaves running asks the socket during the step. Accepted risk of ADR 134 decision 11.
- A process that a tool step or a hook step leaves running, a daemon, lives into a later step. This risk is not accepted. The sweep of `launcher-namespace-sweep` (part 1, and part 2 for a step user) ends it after each step. Task 2.4 is gated on that change.
- One denial hides another. The step end carries one count for each reason, so each reason with a count above 0 reaches the audit entry.
- A launcher ends with `ExitUnreported` or a crash. It sends no step end, so its denial counts are lost. The guide says so.
- The audit store fails at the step end. The server answers 503 and the launcher sends the step end again.

## Risks

- The child owns each file from its creation. A file made by the launcher process would have the launcher as owner. The `fstat` check of the owner refuses it.
- `SO_PEERCRED` gives the credentials at `connect` time. A peer that changes its user ID after `connect` keeps the old one. A step user has no `CAP_SETUID`, so it cannot change its user ID.
- The socket path limit of `launcher-step-user` refuses a `--secrets-dir` longer than 55 bytes.
- A field of a credential file that a step prints alone is not masked. The mask is the whole content. The guide says so.
