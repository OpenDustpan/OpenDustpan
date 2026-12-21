# Spike: OpenTofu and the Pulumi CLI in a WASI sandbox

Status: spike, 2026-12-21. Documents only, no product code. The project
owner asked for it. It finds out if a machine runner can run OpenTofu and
the Pulumi CLI inside a WebAssembly runtime with WASI, as a possible fourth
isolation kind next to `firecracker`, `gvisor` and `process` (ADR 137
decision 2, `runner.Isolation` in `pkg/runner`). The prototype code is not
in the repository. The section "Reproduce" gives each step.

Verdict: **succeeds in part.** OpenTofu `init`, `plan` and `apply` with
two real providers (`random` and `http`) ran fully inside wazero, with no
process start. The only network of the guest was one host function that
connects to a stand-in for the job proxy. It needs a fork of OpenTofu and a rebuild of each provider.
It is 18 to 49 times slower than native in wall time, and uses about 13
times more memory. The Pulumi CLI did not run: the spike found a route for
Pulumi YAML only, and did not build it.

## Why

Teams that run infrastructure as code on shared infrastructure need an
isolation that takes less infrastructure work than gVisor (`runsc`) or
Firecracker (`/dev/kvm`). The owner wants a team to "deploy this one thing"
and get runners that OpenDustpan manages. The owner accepts that it is
slow. This spike measures how slow, and says what the route needs.

## Method

- Machine: one Linux VM (kernel 6.18.44, itself a Firecracker guest), 4
  vCPU Intel Xeon at 2.10 GHz, 16 GiB of memory, amd64. Go 1.27.4, and the
  toolchain 1.27.5 that OpenTofu asks for.
- Sources: OpenTofu v1.13.12 (`a8c66aa9`), terraform-provider-random 3.9.1
  (`c6d5d6c9`), terraform-provider-http 3.6.3 (`fe3177fe`), wazero v1.12.0,
  Pulumi v3.282.0 (`563a2a12`), Pulumi YAML v1.41.1 (`a6234ccd`). All from
  their own repositories through the Go module proxy or `git clone`.
- Wasmtime: the classifier of the agent session refused the download of the
  Wasmtime 52.0.0 release binary. The spike did not work around the
  refusal, and did not use `wasmtime-go`, which bundles the same prebuilt
  library. So Wasmtime has no measurement here. Its comparison comes from
  its documentation only.
- A host program (`wasihost`, 270 lines of Go, wazero only, `CGO_ENABLED=0`,
  a static binary of 7.6 MiB) runs one WASI preview 1 module with one
  preopened directory as `/`, a memory cap, a deadline, a compilation
  cache, and four host functions for the network (see "Network").
- A fake service (`fakes`) serves a fake cloud API on `127.0.0.1:18080`
  (plain HTTP) and `127.0.0.1:18443` (TLS, self-signed CA for
  `api.fake.test`), with a delay of 20 ms for each answer. It also runs a
  stand-in for the job proxy on `127.0.0.1:18081`: a forward proxy for
  plain HTTP and `CONNECT` that allows only the host `api.fake.test` and
  logs each refusal. No public cloud and no real credential took part.
- Benchmark: `bench.sh 5`. For each of 5 repetitions, each configuration
  and each variant, a fresh directory, then `init`, `plan -out=p` and
  `apply p`. A wrapper (`measure`) gives the wall time and the peak RSS of
  the largest process of the tree (`RUSAGE_CHILDREN`, so for the native
  variants with provider processes it is the largest one process, not the
  sum). 120 runs, each with exit code 0.
- Variants:
  - `native-stock`: unchanged OpenTofu v1.13.12 for `linux/amd64`, with
    the providers as separate processes from a local mirror
    (`-plugin-dir`).
  - `native-linked`: the forked OpenTofu for `linux/amd64`, with the same
    providers linked into the binary (`TOFU_LINKED_PROVIDERS=1`).
  - `native-linked-1cpu`: as `native-linked`, with `GOMAXPROCS=1`. A Go
    module for `wasip1` runs on one thread, so this variant shows the cost
    of one core.
  - `wasi`: the forked OpenTofu for `wasip1/wasm` in `wasihost`, with a
    warm compilation cache.
- Configurations:
  - `random`: 50 `random_pet`, 50 `random_id` and 1 `random_password`
    (101 resources, no network).
  - `http`: 20 `data "http"` reads of `http://api.fake.test:18080/v1/items/N`
    through the job proxy, and 20 `random_id` that depend on them.

## Results

### Can OpenTofu build for `wasip1`?

Not unchanged. `GOOS=wasip1 GOARCH=wasm go build ./cmd/tofu` on v1.13.12
fails in 5 packages: `bgentry/speakeasy` (no terminal), the azblob
`internal/shared` package (no `mmap`), `hashicorp/go-sockaddr` (no route
table), OpenTofu `internal/flock` (no `fcntl` lock) and `chzyer/readline`
(no terminal). After those, `apparentlymart/go-userdirs` panics at the
start ("cannot determine user directories on OS wasip1"), and two copies of
`tfplugin5.proto` panic in the protobuf registry when the fork links a
provider in.

The fork that runs has these changes (287 added and 23 removed lines in 17
files of OpenTofu, plus one small file or build tag in each of 5 copied
third-party packages):

| Change | Why |
| --- | --- |
| Remove the state backends `azurerm`, `consul`, `cos`, `gcs`, `kubernetes`, `oss`, `pg` and `s3` from `internal/backend/init` | Their SDKs do not build for `wasip1`. `local`, `remote`, `http`, `inmem` and `cloud` stay. |
| A `wasip1` file for `internal/flock` with no-op locks | WASI preview 1 has no file locks. One tofu runs in each sandbox. |
| A `wasip1` stub for interactive `tofu console`, and for secret input | No terminal. |
| A `wasip1` build tag or file in `speakeasy`, `go-sockaddr`, azblob `internal/shared`, `go-userdirs` | Each has no `wasip1` file. |
| Build flag `-X google.golang.org/protobuf/reflect/protoregistry.conflictPolicy=ignore` | OpenTofu and `terraform-plugin-go` both register `tfplugin5.proto`. |
| Linked providers (`internal/command/linked_providers.go`, 66 lines) | See "Providers". |
| `internal/jobnet` (128 lines) and a dial hook in a copy of `go-cleanhttp` | See "Network". |

### Providers

A provider is a separate program that OpenTofu starts and reaches over gRPC
on a socket (`go-plugin`). WASI preview 1 has no process start and no
listening socket of the host. The route that works:

1. Copy the `internal/provider` package of each provider into the fork, and
   build it into the tofu module.
2. For each linked provider, the provider factory makes a gRPC server with
   `tf5server.GRPCProviderPlugin` of `terraform-plugin-go`, serves it on an
   in-memory listener (`google.golang.org/grpc/test/bufconn`), and gives
   OpenTofu's own `plugin.GRPCProvider` a client on that listener. The
   provider code, the gRPC code and OpenTofu do not change.
3. `tofu init` treats a linked provider as unmanaged: it installs nothing
   and writes no lock entry for it.

So OpenTofu `init`, `plan` and `apply` ran with `random` and `http`, with
no process start. A provisioner `local-exec` fails as expected:
`Failed to initialize pipe for output: pipe: Not implemented on wasip1`.

What this route needs for each provider:

- The Go source of the provider, and a rebuild for each provider version.
  The team cannot bring a provider binary. The build of the module fixes
  the set of providers.
- Its dependencies must build for `wasip1`. This spike did not try a large
  provider such as AWS. Its size and its build for `wasip1` are not known
  from this spike.
- One version of each shared Go module for OpenTofu and all providers in one
  module graph. A conflict between provider versions blocks the build.

The Go toolchain also has an in-process fake network on `wasip1`
(`net/net_fake.go`): `net.Listen("tcp", "127.0.0.1:0")` and a dial to that
port work inside one module, and a dial to each other address fails with
"connection refused" (`fakenet` test). So the `go-plugin` reattach path
could also work without `bufconn`. The spike did not test it.

### Network

wazero has no outbound socket for a guest: its `experimental/sock` package
gives only preopened listeners (`WithTCPListener`). Go on `wasip1` has no
outbound socket either: `net.FileConn` on a preopened socket is the only
real one, and `net.Dial` goes to the fake network. So the spike added four
host functions in a module `dustpan`: `dial`, `recv`, `send` and `close`.

- `dial` accepts exactly one address, the job proxy, from the flag
  `-allow`. It refuses each other address, logs the refusal and returns an
  error. It opens at most 64 connections.
- `recv` never blocks: a host goroutine buffers what the peer sends, and
  `recv` returns "again" when the buffer is empty. A Go module for `wasip1`
  runs on one thread, so a blocking host call would stop every goroutine of
  the guest. The guest polls with a sleep of 50 µs that doubles up to 2 ms.
- In the guest, `internal/jobnet` sets the dialer of
  `http.DefaultTransport` and a new `DialHook` of `go-cleanhttp`. The
  `http` provider clones `http.DefaultTransport`. The `http` state backend
  uses `go-retryablehttp`, which uses `go-cleanhttp`, and the module
  installer and the provider mirror use `internal/httpclient`, which also
  uses `go-cleanhttp`. The spike did not read the client of the `cloud`
  backend. An HTTP
  client that makes its own `net.Dialer` and does not use either one
  bypasses the hook and reaches only the fake network, so it fails closed.
  Each such client needs a patch.
- The tools use `HTTP_PROXY` and `HTTPS_PROXY` as today. The job proxy
  sees each request, as with ADR 430 decision 1, where a forwarder on
  loopback sends each connection over one socket to the job proxy. Here the
  host function takes the place of the forwarder and the socket.

Checks, each with its observed result:

| Check | Result |
| --- | --- |
| `http` configuration through the job proxy | 20 forwarded, 20 answered (proxy log) |
| Direct URL `http://127.0.0.1:18080/...`, no proxy variable | 20 times `wasihost: dial "127.0.0.1:18080" refused: not the job proxy` |
| HTTPS through `CONNECT`, CA in `SSL_CERT_FILE=/fake-ca.pem` | apply complete, `region = "fake-1"` |
| HTTPS with no CA file | `x509: certificate signed by unknown authority` |
| State on backend `http` at `http://api.fake.test:18080/state`, before the `go-cleanhttp` hook | `connect: Connection refused` (fake network) |
| The same, after the hook | init, plan, apply of 101 resources, and 20,918 bytes of state on the fake |

The WASI interfaces for the network compare as follows:

| Interface | Fit |
| --- | --- |
| Custom host functions (this spike) | Works with Go `wasip1` today. Each HTTP client needs the hook. The host has full control of the destination. |
| `wasi-sockets` (WASI preview 2) | Wasmtime has it, with `socket_addr_check` for each address and `allow_tcp` off by default. Go has no `wasip2` target: `go tool dist list` on Go 1.27.4 lists only `js/wasm` and `wasip1/wasm`. So OpenTofu cannot use it now. |
| `wasi-http` (WASI preview 2) | The same limit: no Go `wasip2` target. It would also need a Go `RoundTripper` for it. |

### Runtimes

| Property | wazero v1.12.0 (measured) | Wasmtime (documentation only, not measured) |
| --- | --- | --- |
| Language, cgo | Go, no cgo. Links into the runner as a library. | Rust. From Go it needs cgo (`wasmtime-go`), or a second program. |
| One static binary | Yes: `wasihost` is 7.6 MiB, statically linked | Not in the Go runner without cgo |
| WASI | Preview 1. No preview 2, no outbound socket. | Preview 1 and preview 2 (`wasi-sockets`, `wasi-http`). The CLI options include `-S tcp` and `-S tcplisten` (listen only, legacy preview 1). The embedding API has `inherit_network` (all addresses) and `socket_addr_check` (a check for each address). |
| Memory cap | `WithMemoryLimitPages` on linear memory. Checked: the `random` plan works with 128 MiB, and fails with `fatal error: out of memory` at 96 MiB, with the host intact. It does not limit the memory of the host for compiled code. | `StoreLimitsBuilder::memory_size` for each linear memory |
| CPU and time | `WithCloseOnContextDone`: the context deadline ends the guest. Checked with a deadline of 3 s. No fuel, no CPU share. | Fuel (`consume_fuel`) and epoch interruption (`epoch_interruption`) |
| Files | `FSConfig.WithDirMount`: one host directory as `/`. Checked: `fileexists("/etc/passwd")` and `fileexists("../../../../etc/passwd")` are both false. No size limit. | Preopened directories |
| Compiler | Compiler ("wazevo") or interpreter. Compilation cache on disk. | Cranelift, also ahead-of-time |

wazero is not a dependency of OpenDustpan now (`grep -n wazero go.mod`
gives no output). A product route adds it, and the owner approves each new
dependency. The SQLite store already runs a Wasm build of SQLite, but
through `wasm2go`, which translates the Wasm module to Go source (RFC 140).
A third route could translate the tofu module to Go the same way, with no
compiler at run time. The spike did not try it. The module is 156 MB, so
the size of the Go source and the build time are not known.

### Performance

Median of 5 runs, wall time in seconds. RSS is the peak of the largest
process.

| Configuration | Step | native-stock | native-linked | native-linked-1cpu | wasi | wasi / native-stock |
| --- | --- | --- | --- | --- | --- | --- |
| random | init | 0.062 | 0.032 | 0.030 | 2.742 | 44 |
| random | plan | 0.327 | 0.142 | 0.280 | 11.520 | 35 |
| random | apply | 0.346 | 0.181 | 0.508 | 16.937 | 49 |
| http | init | 0.065 | 0.035 | 0.029 | 2.791 | 43 |
| http | plan | 0.507 | 0.174 | 0.287 | 9.153 | 18 |
| http | apply | 0.306 | 0.123 | 0.197 | 8.836 | 29 |

| Configuration | native-stock peak RSS | wasi peak RSS |
| --- | --- | --- |
| random | 94 MiB | 1,258 MiB |
| http | 101 MiB | 1,258 MiB |

Range of the 5 runs of `wasi`: `random` plan 11.44 to 13.90 s, apply 15.58
to 18.09 s. `http` plan 8.24 to 9.88 s, apply 8.02 to 9.50 s.

Fixed costs of the `wasi` variant:

- Each run loads the compiled module from the cache: 1.9 to 2.1 s
  (`wasihost` line `compile=`), with an RSS of 1,166 MiB before the guest
  starts. The cache holds 1.1 GiB on disk for a module of 156 MB. The RSS
  is probably mostly that compiled code. The guest itself ran the `random`
  plan in 128 MiB of linear memory.
- The first run after a new module compiles it: 66.4 s and 68.6 s on two
  builds, with a peak RSS of 2,186 MiB.
- The wazero interpreter is slower again: `tofu version` 11.6 s, and a
  `plan` of the `random` configuration with no changes 115.5 s with a peak
  RSS of 4,752 MiB, against 15.2 s with the compiler.

Without the load of about 2 s, the guest code of the `random` plan runs
about 34 times slower than `native-linked-1cpu` (9.5 s against 0.28 s).
The spike did not profile where the time goes.

A full `init`, `plan` and `apply` takes 31.2 s for `random` and 20.8 s
for `http` in the sandbox, against 0.7 s and 0.9 s native. A run after a
new tofu module adds about 67 s once on each host.

The state run with the `go-cleanhttp` hook used a later build of the
module than the benchmark. Its times (init 2.7 s, plan 11.8 s, apply
15.2 s) are in the range of the `random` row.

### Isolation

What the WASI sandbox stops, as tested or by its design:

- A process start: there is no WASI function for it. `local-exec`,
  `data "external"`, a git module source and a provider binary from the
  team all fail.
- A file outside the preopened directory: the guest has no path to it.
- A connection to an address other than the job proxy: the host function
  refuses it.
- Growth of linear memory past the cap: the guest ends with "out of
  memory".
- A run past the deadline: the context closes the module.

What it does not stop:

- A bug in the WebAssembly runtime, for example in the code that the
  wazero compiler makes, or in its bounds checks. The compiler and the
  host functions are in the trusted computing base. Wasmtime has the same
  class of risk in Cranelift.
- Side channels in the CPU (Spectre and related). The guest runs in the
  address space of the host program. A host program that holds a secret of
  another claim exposes it to that risk. One host process for each claim,
  with no other secret, limits that.
- Resource use outside linear memory: the compiled code (1.1 GiB of RSS
  here), host goroutines and buffers, disk writes in the preopened
  directory (no quota), and CPU (wazero has no fuel). The coordinator
  must add limits of the operating system: one process for each claim
  with `RLIMIT_AS` or a cgroup, a size limit for the directory, a CPU
  share.
- An attack through the host functions: each one is new code at the
  boundary, with hostile input from the guest.

Compared with the other kinds:

| | `process` | WASI sandbox | `gvisor` | `firecracker` |
| --- | --- | --- | --- | --- |
| Boundary | Linux namespaces and seccomp on the host kernel | WebAssembly runtime in a user process | Kernel in user space (Sentry) | Hardware virtualization and a guest kernel |
| Interface of the guest | All Linux syscalls that seccomp allows | About 44 WASI preview 1 functions (as wazero names them) and 4 host functions | Most Linux syscalls, in the Sentry | A virtual machine |
| Runs the image of the team | Yes | No: one module that the release builds | Yes | Yes |
| Host needs | A user namespace | Nothing special | `runsc` | `/dev/kvm` |
| Unchanged tools and providers | Yes | No | Yes | Yes |

The narrow interface is a real strength: the guest sees a small set of
functions with exact semantics. But all that the guest does runs in the
memory of one user process, behind one compiler. This spike puts the WASI
sandbox above `process` and below `gvisor` and `firecracker`. That is an
opinion from the facts above, not a measurement.

### Pulumi CLI

The Pulumi CLI did not run in the sandbox. Facts from its source:

- The engine starts each plugin (language host, provider, analyzer) with
  `exec.Command` (`sdk/go/common/resource/plugin/plugin.go:596`) and reads
  a TCP port from the standard output of the plugin.
- The engine and each plugin serve gRPC on `127.0.0.1` with
  `net.Listen("tcp", ...)` (`sdk/go/common/util/rpcutil/serve.go:80`). The
  engine serves the resource monitor that the language host calls
  (`pkg/resource/deploy/source_eval.go:546`).
- `GOOS=wasip1 go build ./cmd/pulumi` fails in 13 packages at the first
  layer: `djherbis/times`, `moby/term`, `survey/v2/terminal`,
  `muesli/termenv`, the Pulumi `third_party/clipboard`, `edsrzf/mmap-go`,
  `pkg/term/termios`, `vbauerster/cupwriter`, Pulumi `util/nosleep`, azblob
  `internal/shared`, `go-sockaddr`, `atotto/clipboard`, `bubbletea/v2`.
  Packages behind these were not tried.
- The YAML language host (`cmd/pulumi-language-yaml`) fails in 5 packages
  at the first layer.

The route that could work, from these facts:

1. Port the CLI to `wasip1` as for OpenTofu (terminal, `mmap`, clipboard
   and the cloud SDKs out).
2. Replace the process start of a plugin with a call into Go code linked
   into the same module, in a goroutine, that writes its port to a pipe in
   memory. The gRPC listeners and dials on `127.0.0.1` can stay unchanged,
   because the Go fake network of `wasip1` carries them inside one module
   (checked with `fakenet`, not with Pulumi).
3. Link the YAML language host. Pulumi YAML runs the template inside the
   language host, so no other process is necessary.
4. Link each provider. The bridge of Pulumi wraps many Terraform
   providers, so each such provider also links the bridge.

Program languages:

- YAML: possible by the route above.
- Go: the CLI builds a Go program with the Go toolchain at run time. A Go
  compiler in the sandbox is not practical. A program that the team builds
  for `wasip1` in advance would need the same linking.
- Node.js, TypeScript, Python, .NET, Java: the runtime of the language must
  run in the sandbox, with the Pulumi SDK and its gRPC library. The spike
  did not try them. It found no evidence that any of them can work now.

### Operation

What "deploy one thing" would be for the WASI route:

- The runner binary with wazero linked in, pure Go and static, as today.
  No privileged mode, no `/dev/kvm`, no `runsc`, no user namespace, no
  `CAP_NET_ADMIN`. It runs in an unprivileged container or on a laptop.
- One module for each tool version, from the release: 156 MB for the tofu
  module of this spike, plus about 1.1 GiB of cache on the disk of each
  host after the first compile of 66 s. The release could ship the module
  as an OCI artifact.
- About 1.3 GiB of memory for each concurrent claim, as measured here.
- The team cannot choose its providers or tools: only the set in the
  module of the release. Preparation and completion steps that run a
  program of the team (ADR 134 decision 5: "The launcher starts `Args[0]`
  with `Args[1:]`") cannot run.

## Work for each route

Sizes: S is days, M is weeks, L is months, for one person.

| Item | Size | Notes |
| --- | --- | --- |
| OpenTofu fork for `wasip1`, kept current with each OpenTofu release | M, then S for each release | 17 files and 5 third-party packages in this spike. Upstream may accept the build tags. |
| Provider catalog: linked providers, one module graph, one build per release | L, and ongoing | Each provider is a rebuild. The spike did not try a large provider. |
| Network: host functions, guest hook, a patch for each HTTP client that does not use the hook | M | Security code: a hostile-case table for each layer. |
| Coordinator kind: one host process for each claim, limits of the operating system, the job proxy, the handoff | M | The launcher contract needs a change: no step is a process in the sandbox. |
| Add wazero as a dependency | S | Needs the approval of the owner. |
| Wasmtime instead of wazero | M | Needs a Rust program or cgo. It gives fuel, epochs and `wasi-sockets`, but Go has no `wasip2` target. |
| Pulumi CLI with Pulumi YAML | L | Port of the CLI, plugin start in process, linked language host and providers. |
| Pulumi CLI with Node.js or Python | Not known | No evidence that it can work. |

## Reproduce

All files are in `/var/tmp/wasi-spike`. The commands assume Go 1.27 with
`GOTOOLCHAIN=auto`, and no `AWS_*` variable.

1. Get the sources:
   `git clone --depth 1 --branch v1.13.12 https://github.com/opentofu/opentofu src/opentofu`,
   then the default branches of `hashicorp/terraform-provider-random` and
   `hashicorp/terraform-provider-http` at the commits in "Method".
2. Try the unchanged build:
   `cd src/opentofu && GOOS=wasip1 GOARCH=wasm go build ./cmd/tofu`.
   Expect the 5 failing packages.
3. Copy `src/opentofu` to `src/opentofu-wasi` and make the changes of the
   table in "Can OpenTofu build for `wasip1`?":
   - copy `speakeasy` v0.2.0, `go-sockaddr` v1.0.7, azblob v1.8.0,
     `go-userdirs` `b0c018a67c13` and `go-cleanhttp` v0.5.2 from the module
     cache to `third/`, add `wasip1` to their build tags or add a
     `wasip1` file, and add a `replace` for each one.
   - copy `internal/` of both providers to `internal/linked/random` and
     `internal/linked/http` without tests, and rewrite their import paths.
   - `go get github.com/hashicorp/terraform-plugin-framework@v1.19.0
     github.com/hashicorp/terraform-plugin-framework-validators@v0.19.0
     github.com/hashicorp/terraform-plugin-go@v0.31.0
     github.com/dustinkirkland/golang-petname@v0.0.0-20240428194347-eebcea082ee0`,
     then `go mod tidy`.
4. Build:
   `LDF='-s -w -X google.golang.org/protobuf/reflect/protoregistry.conflictPolicy=ignore'`,
   `GOOS=wasip1 GOARCH=wasm go build -ldflags "$LDF" -o bin/tofu.wasm ./cmd/tofu`,
   `go build -ldflags "$LDF" -o bin/tofu-linked ./cmd/tofu`, and
   `go build -ldflags '-s -w' -o bin/tofu-native ./cmd/tofu` in the
   unchanged copy. Build both providers with `CGO_ENABLED=0` and put them
   in `mirror/registry.opentofu.org/hashicorp/<name>/<version>/linux_amd64/`.
5. Build `host/` (wazero v1.12.0), `fakes/` and `measure/` with
   `CGO_ENABLED=0`.
6. Start `bin/fakes`. Run one tool command in the sandbox:
   `bin/wasihost -dir <dir> -cache cache -allow 127.0.0.1:18081 -env HOME=/
   -env TF_INPUT=0 -env HTTP_PROXY=http://127.0.0.1:18081 bin/tofu.wasm plan`.
7. Run `./bench.sh 5`. It writes `results.tsv` with one line for each run.
8. Checks: `-mem 96` and `-mem 128` for the memory cap, `-timeout 3s`
   for the deadline, `-interp` for the interpreter, the configurations
   `https` (`SSL_CERT_FILE`) and `state` (backend `http`), and the
   configuration with `fileexists` and `local-exec`.
9. Pulumi: `cd src/pulumi/pkg && GOOS=wasip1 GOARCH=wasm go build ./cmd/pulumi`,
   and `cd src/pulumi-yaml && GOOS=wasip1 GOARCH=wasm go build
   ./cmd/pulumi-language-yaml`.

## Verdict

**Succeeds in part.**

- OpenTofu: succeeds. `init`, `plan` and `apply` with the real providers
  `random` and `http` ran fully inside the sandbox, with state on a remote
  HTTP backend and every connection through the job proxy, and with no
  process start for user code. It needs a fork of OpenTofu, a rebuild of
  each provider into one module, and a hook in each HTTP client. It is 18
  to 49 times slower than native in wall time (a full run of 21 to 31 s
  against under 1 s), with about 2 s of start for each command, 66 s of
  compile once for each new module on each host, and about 1.3 GiB of
  memory against about 0.1 GiB.
- Pulumi CLI: not done. Pulumi YAML has a route of size L. No other
  program language has a known route.
- What is missing for a product: a provider catalog that the team cannot
  extend with its own binaries, a fourth isolation kind in the runner, a
  launcher contract with no process steps, and limits of the operating
  system around the runtime.
</content>
</invoke>
