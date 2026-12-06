## Context

The launcher has a helper client (`pkg/launcher/helper`) but no server. It never asks the session for the credentials of a step. A tool step with a profile fails in `refuseStep`. This change adds the credential files of the profile, the helper socket server and the peer check that ADR 134 decision 11 requires. It builds on `stepIdentity` of `launcher-step-user`.

## Decisions

- One source: `protocol.CredentialsResponse` from `PathSessionCredentials`, asked once before each tool step. The token and the files come from it only.
- The files and the socket are in the step directory. The step directory goes away at the step end, with all of its contents.
- One request on each connection. The wire format is the format of the existing client: one JSON line `{"kind","host"}` in, one JSON line `{"token"}` out.
- The answer uses `launcher.OpenTofuAnswer`. The Git kind answers no token, because no protocol field carries a forge token.
- No new exit code. Start checks use `ExitUsage` and `ExitSandbox`. A failure during a step fails that step.

## Structure

- NEW `pkg/launcher/run/credfiles.go`: `writeProfileFiles(root *os.Root, id stepIdentity, files []protocol.CredentialFile) ([]string, error)`. It returns the variable lines `NAME=<path>`.
- NEW `pkg/launcher/run/helpersrv.go`: an unexported type `helperServer`. Only `startHelper` makes one. It holds the listener, the expected peer UID, the server URL and the token. Its fields are unexported, so no caller can change the peer UID after the start.
- NEW `pkg/launcher/run/peercred_linux.go`: `peerUID(c *net.UnixConn) (uint32, error)` with `syscall.GetsockoptUcred(fd, SOL_SOCKET, SO_PEERCRED)`. Standard library only. The `run` mode is Linux only.
- `pkg/profile`: NEW `func CheckFileVariable(name string) error` with the pattern and the denylist of Q1. The profile save of `exports.files` (pkg/profile/exports.go) and `writeProfileFiles` both call it. Each call is a separate layer.
- (read only) `pkg/launcher/helper/helper.go`: `ValidHost`, `MaxHost` and the request shape. The server reuses `ValidHost` and does not copy it.

## Contract

```go
// pkg/launcher
const (
    MaxCredentialFiles     = 64        // Q4
    MaxCredentialFileBytes = 64 << 10  // Q4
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
    ErrSocketPath     = errors.New("helper socket path is too long")
    ErrPeerCred       = errors.New("peer credentials are not available")
)

// pkg/launcher/run (unexported)
func startHelper(root *os.Root, dir string, id stepIdentity, server *url.URL, token string, rec denialRecorder) (*helperServer, error)
func (s *helperServer) Close() error // stops the listener, waits for each connection, unlinks the socket
```

- `ErrSocketPath` and `ErrPeerCred` end the launcher before the handoff, with `ExitUsage` and `ExitSandbox`.
- `ErrCredentialFile`, `ErrCredentialVar` and a `startHelper` error fail the step before its start.
- `ErrHelperPeer` and `ErrHelperRequest` close one connection and record one denial. The step continues.
- The step end carries `helperDenied` (a count) and `helperDeniedReason` (the first reason). The server writes one audit entry `runner.helper.denied` for each step with a count above 0 (Q2, lead, 2026-12-06).
- Order (Q5, lead, 2026-12-06). The launcher creates the step directory and `profile/` as its own user. It creates each file and sets its owner before the first byte. It binds the socket. Last, it gives `profile/` and the step directory to the step user.

## Variable rule (Q1, lead, 2026-12-06)

Pattern `^[A-Z][A-Z0-9_]{0,63}$`. The denylist has two prefix rules: `DUSTPAN_` and `LD_`. The prefix `DUSTPAN_` covers `DUSTPAN_JOB_ID`, `DUSTPAN_PHASE`, `DUSTPAN_STEP`, `DUSTPAN_UNIT`, `DUSTPAN_NAMESPACE`, `DUSTPAN_COMMIT`, `DUSTPAN_SERVER_URL`, `DUSTPAN_SWEEP_REPORT` and `DUSTPAN_HELPER_SOCKET`. The prefix `LD_` covers `LD_PRELOAD`, `LD_LIBRARY_PATH` and `LD_AUDIT`. The denylist has these exact names: `PATH`, `HOME`, `TMPDIR`, `LANG`, `TF_CLI_CONFIG_FILE`, `PULUMI_HOME`, `PULUMI_BACKEND_URL`, `GIT_CONFIG_GLOBAL`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, `AWS_CA_BUNDLE`, `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`. The pattern refuses the lower-case names `https_proxy`, `http_proxy` and `no_proxy`. The catalog of code rules records the rule.

## Layers (defense in depth)

| Layer | Input | Guard | Test of the layer | Removal test |
| --- | --- | --- | --- | --- |
| 1. Boundary allowlist | `CredentialFile.Name` | `^[a-z0-9][a-z0-9._-]{0,62}$`, no `..`, unique | `TestCredentialFilesRefuseHostileNames` | remove the pattern: the row `../x` writes |
| 1. Boundary allowlist | `PathVariable` | the Q1 rule | `TestCredentialFilesRefuseHostileVariables` | remove the denylist: the row `LD_PRELOAD` passes |
| 1. Boundary allowlist | count and size | Q4 limits | `TestCredentialFilesRefuseLimits` | remove the total check: the 1 MiB + 1 row writes |
| 1. Boundary allowlist | request line | size, `DisallowUnknownFields`, kind in {`opentofu`, `git`}, `helper.ValidHost` | `TestHelperServerRefusesHostileRequests` | remove the kind check: the row `ssh` answers |
| 2. Containment | file path | `os.Root` on `<step>/profile`, `O_CREATE`, `O_EXCL`, `O_NOFOLLOW` | `TestCredentialFilesStayInRoot` | replace `root.OpenFile` with `os.OpenFile`: the link row writes outside |
| 2. Containment | socket path | `filepath.Rel` check after `Clean`, `Lstat` gives a socket | `TestHelperSocketPathContained` | remove the check: the row with a link at the name binds |
| 3. Smallest effect | modes and owner | 0600 files and socket, 0700 directory, owner from `stepIdentity` before the first byte, `fstat` check | `TestHelperSocketModeAndOwner`, `TestCredentialFilesModeAndOwner` | remove the `fstat` check: the fake no-op `fchown` row passes |
| 3. Smallest effect | time and count | read deadline, connection cap, tool step only, close and unlink at the step end | `TestHelperServerLimits`, `TestHookStepGetsNoSocket` | remove the deadline: the slow row blocks past 5 s |
| 4. Point of use | peer | `peerUID(conn) == id.uid` on each connection, before the read | `TestHelperSocketRefusesAnotherPeer` | remove the compare: the other-UID row gets a token |
| 5. Fail closed | errors | any error closes the connection with no bytes; a `peerUID` error is a denial; denial recorded (Q2) | `TestHelperServerFailsClosed` | return the answer on error: the `peerUID` error row gets a token |

Each redundant check has a defense-in-depth comment. The server check of `ValidHost` stays although the client checks the host too. The `os.Root` stays although the name pattern refuses `/` and `..`.

## Threat model

- A process of another user on the same host connects to the socket. Layer 4 refuses it. Layer 3 (mode 0600) refuses it first when the step user differs from that user.
- A hostile profile sets a variable that changes the process start. Layer 1 (Q1) refuses it.
- A hostile profile names a file `../../launcher`. Layers 1 and 2 refuse it.
- A step places a link at `profile/` or `helper.sock` before the launcher writes. Layer 2 refuses it. The step directory is new for each step.
- A tool step asks for a token for another host. `OpenTofuAnswer` gives `{}`.
- A slow or many-connection client. Layer 3 limits it.
- A process that the tool step leaves running asks the socket during the step. Accepted risk of ADR 134 decision 11. The ADR 414 sweep ends it.

## Risks

- The directory goes to the step user last (Q5). Until then a step process cannot open it, because no step has started.
- `fchown` to another user needs `CAP_CHOWN`. The capability set comes from `launcher-step-user`. If that change does not keep `CAP_CHOWN`, task 0.3 stops and reports.
- `SO_PEERCRED` gives the credentials at `connect` time. A peer that changes its user ID after `connect` keeps the old one. A step user has no `CAP_SETUID`, so it cannot change its user ID.
- The socket path limit of 107 bytes can refuse a long `--secrets-dir`. The start check gives the length and the flag.
