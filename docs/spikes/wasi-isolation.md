# Spike: OpenTofu and the Pulumi CLI in a WASI sandbox

Status: spike, 2026-12-21. Documents only, no product code. The project
owner asked for it. It finds out if a machine runner can run OpenTofu and
the Pulumi CLI inside a WebAssembly runtime with WASI, as a possible fourth
isolation kind next to `firecracker`, `gvisor` and `process` (ADR 137
decision 2, `runner.Isolation` in `pkg/runner`). The prototype code is not
in the repository. The section "Reproduce" gives each step.

Verdict, for each route:

- **Route A, the tools built for `wasip1`: succeeds in part.** OpenTofu
  `init`, `plan` and `apply` with two real providers (`random` and `http`)
  ran fully inside wazero, with no process start. The only network of the
  guest was one host function that connects to a stand-in for the job
  proxy. It needs a fork of OpenTofu, and a rebuild from source of each
  provider into one module, from a catalog that no registry gives. It is
  18 to 49 times slower than native in wall time, and uses about 13 times
  more memory. Of the Pulumi languages, only YAML (size L) and Go (size L)
  have a route. Python, Node.js, .NET and Java fail now.
- **Route B, an emulator in the sandbox: succeeds, but is too slow
  now.** `container2wasm` put an Alpine image with the official tofu
  1.13.12 binary and the official `random` 3.9.1 archive into one WASI
  module. In wazero, `init`, `plan` and `apply` of the same 101 resources
  passed, with no change to any binary. It is 530 to 1,090 times slower
  than native, and 28 to 48 times slower than route A: 16 minutes for
  `init`, `plan` and `apply`, against 31 s for route A and 1.1 s native.
  A profile puts 52% of the time in the interpreter of Bochs and 22% in the
  exit checks of wazero.
- **Recommendation:** spend the next work on the speed of route B, with a
  time box (size M): first remove the exit checks (S: their removal saved
  15% of the time of a shell loop), then
  a prototype of a translation of guest code to Wasm. Route B has one
  problem, speed. Route A has problems in its structure: the fork, a
  provider catalog that no registry gives, the loss of signatures and the
  lock file, and four Pulumi languages with no route. Use route A, for a
  fixed catalog of OpenTofu providers, only if the prototype fails.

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
- Sources: OpenTofu v1.13.12 (`a8c66aa9`), wazero v1.12.0, Pulumi
  v3.282.0 (`563a2a12`), Pulumi YAML v1.41.1 (`a6234ccd`). The providers
  `random` and `http` are the default branches of their repositories at
  `c6d5d6c9` and `fe3177fe`. The top entries of their changelogs are 3.9.1
  and 3.6.3, but these commits are not the tags: tag `v3.9.1` is `b59b1791`
  and tag `v3.6.3` is `ec52495f`. All from their own repositories through
  the Go module proxy or `git clone`.
- Refusals: the classifier of the agent session refused three steps. The
  spike did not work around them:
  - The download of the Wasmtime 52.0.0 release binary. The spike also did
    not use `wasmtime-go`, which bundles the same prebuilt library. So
    Wasmtime has no measurement here. Its comparison comes from its
    documentation only.
  - The download of the Pulumi CLI v3.282.0 release from
    `get.pulumi.com`. So no Pulumi program ran end to end.
  - The run of `c2w` on the prepared image. Later a person approved it,
    and route B ran (see "Route B").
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
third-party packages). The line count comes from `git diff --shortstat --
. ':!go.sum' ':!internal/linked' ':!third'` in the fork, so it leaves out
`go.sum`, the copied provider code and the copied third-party packages:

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
- Its dependencies must build for `wasip1`. See "Providers that do not
  build for `wasip1`".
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
| Interface of the guest | All Linux syscalls that seccomp allows | 46 WASI preview 1 functions (the exports of the wazero v1.12.0 module `wasi_snapshot_preview1`, from `ExportedFunctionDefinitions`) and 4 host functions | Most Linux syscalls, in the Sentry | A virtual machine |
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

### Pulumi languages

A Pulumi program runs in the runtime of its language, and talks gRPC to the
engine (the resource monitor) through the Pulumi SDK. So in the sandbox,
the runtime, the SDK, the gRPC library of the language and each dependency
of the team must run on WASI. No end-to-end run was possible: the CLI does
not build for `wasip1`, the classifier refused the download of the CLI, and the Go SDK
does not build for `wasip1` (below).

| Language | WASI runtime | gRPC in the SDK | Dependencies of the team | Verdict |
| --- | --- | --- | --- | --- |
| YAML | The language host is Go, so `wasip1` is upstream. It fails in 5 packages at the first layer. | `grpc-go`, which runs in the tofu module of this spike | None: the template runs in the language host | Possible, size L, with the CLI port |
| Go | `wasip1` is upstream | `grpc-go`. The SDK (`sdk/v3` v3.282.0) fails with `pulumi-random/sdk/v4` v4.21.6. It fails in 4 packages: `muesli/termenv`, the SDK `internal/third_party/clipboard`, `pkg/term/termios`, `djherbis/times` | No cgo on `wasip1`. A module with a file for each operating system and none for `wasip1` fails. Settings: the Go module proxy settings of "Getting providers and plugins". | Possible, size L. Patch the SDK and build the program on the host (the CLI runs `go build` at run time today). Then link it with the engine in one module, or join two modules through host functions. |
| Python | CPython `wasm32-wasi` is tier 2 of PEP 11 since 3.13. `subprocess`, `ssl` and `selectors` are not available on WASI, and the start of threads can be off. | The `pulumi` package 3.282.0 requires `grpcio`, a C extension. None of the 61 files of `grpcio` 1.86.1 on PyPI is for wasm, WASI or Pyodide. | Each package with a C extension needs a WASI build. Each install script that starts a program fails. Settings: the package index (`PIP_INDEX_URL`) and its certificate. | Fails now. It needs `grpcio` for WASI or a gRPC client in pure Python with a WASI transport: size L, not known if possible |
| Node.js, TypeScript | No WASI build of Node.js: its `BUILDING.md` lists no wasm or WASI platform. The spike did not check other JavaScript engines. | `@grpc/grpc-js`, which needs the `http2` and `net` modules of Node.js | Each package with a native addon or an install script fails. Settings: the registry (`npm_config_registry`) and its certificate. | Fails |
| .NET | The spike found no supported WASI platform. The MSTest documentation names custom .NET 10 hosts for browser or WASI, on one thread. | NuGet `Pulumi` 3.122.1 depends on `Grpc.AspNetCore.Server` (a Kestrel server) and `Grpc.Net.Client` | Native libraries fail. Settings: the NuGet source. | Fails |
| Java | The spike found no WASI build of a JVM | Maven `com.pulumi:pulumi` 1.13.2 depends on `grpc-netty-shaded` | Native libraries fail. Settings: the Maven repository. | Fails |

The language host of each language other than YAML also starts the
runtime as a process (for example `python3` or `node`), so it has the
same process start problem as the plugins.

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

## Getting providers and plugins

This section is for route A, where each provider is Go source that the
release builds for `wasip1` and links into the tool module. Route B runs
the release binaries and needs none of it (see "Route B").

### Where the build runs

On the host, or in a build job outside the sandbox. Not in the sandbox:

- The Go toolchain builds for `wasip1`: `cmd/go`, `cmd/compile` and
  `cmd/link` each build. In wazero, `go version` (`go1.27.4 wasip1/wasm`)
  and `go env` work.
- `go build` in wazero fails at once: `RLock /hello/go.mod: unsupported
  operation` (no file locks on WASI preview 1). Past that, `cmd/go` starts
  `compile` and `link` as processes, and `syscall.StartProcess` on
  `wasip1` returns `ENOSYS` (`syscall/syscall_wasip1.go`).
- `compile.wasm` alone, started by hand in wazero, compiled a package with
  no imports to a 1,722-byte archive. The first run took 26.9 s with a peak
  RSS of 1,202 MiB, most of it the compile of `compile.wasm` by wazero.
- So a toolchain in the sandbox needs a `cmd/go` that calls the compiler
  and the linker in process, and a no-op file lock: size L, a fork of the
  Go toolchain.

Build times on the machine of "Method", with `GOOS=wasip1 GOARCH=wasm`:

| Provider | Cold build cache, warm module cache | Warm build cache | Native, cold build cache | Module size |
| --- | --- | --- | --- | --- |
| `random` (default branch) | 35.9 s | 0.19 s | 35.5 s | 36.2 MB |
| `google` (default branch, 8.13.0 not released) | 131 s, with a module cache shared with 7 other providers | not measured | not measured | 291.6 MB |

The shared Go build cache of the agent session (`GOCACHEPROG`) may have
served part of these builds. A build for `wasip1` costs about the same as
a native build. The size of
the module and the compile in wazero are the larger costs: each linked
provider adds its size to the tool module, and each new tool module costs
a compile of about 66 s for 156 MB on each host (see "Performance").

### Discovery: from a provider address to Go source

The registry does not give the source:

- The download API of `registry.opentofu.org` for `hashicorp/random` 3.9.1
  gives `download_url` (a release archive on
  `github.com/opentofu/terraform-provider-random/releases`), `shasum`, the
  URL of `SHA256SUMS`, its `.sig`, and the GPG keys. The versions API gives
  `version`, `protocols`, `platforms`. Neither gives a source repository or
  a Go module path.
- The docs API on `api.opentofu.org` gives `canonical_addr` `opentofu/random`,
  an empty `link`, and an empty `fork_of`.
- The Go module path in `go.mod` of `random` is
  `github.com/terraform-providers/terraform-provider-random`. It matches
  neither the repository `hashicorp/terraform-provider-random` nor the fork
  `opentofu/terraform-provider-random`.
- `proxy.golang.org` refuses `v3.9.1` for both module paths: `invalid
  version: module contains a go.mod file, so module path must match major
  version`. The module path has no `/v3`. So the Go module proxy cannot
  serve the source of the provider at a release version. The build must
  get it with `git` at a tag or a commit.

The Pulumi side has the same gap:

- The Go module of the `random` provider is
  `github.com/pulumi/pulumi-random/provider/v4`. `proxy.golang.org` has no
  tagged version of it (an empty list, and the latest is a pseudo-version
  from 2026-12-21). The lookup of `v4.21.6` fails with `unknown revision
  provider/v4.21.6`: the repository tags `v4.21.6`, not
  `provider/v4.21.6`, which a module in a subdirectory needs.
- A bridged Pulumi provider also links the Terraform provider that it
  wraps, so it needs both sources at matching versions.

So each provider needs a mapping that no registry gives: address and
version to repository URL, module path, subdirectory, and tag or commit. A
built-in catalog can hold it for the providers of the release. For each
other provider, the team must give it.

### Go module proxies

The dependencies of a provider come through the Go module proxy and are
checked against `go.sum` and the checksum database. The build reads these
settings:

| Setting | Need |
| --- | --- |
| `GOPROXY` | The proxy URL, or `off` with a module cache filled in advance |
| `GOSUMDB`, `GONOSUMDB` | The checksum database, or the modules that skip it |
| `GOPRIVATE` | Private modules of the team, which skip the proxy and the checksum database |
| `GOFLAGS=-mod=mod` | Only when the build changes `go.mod` (a fork such as this spike's, or one module graph for many providers). An unchanged provider builds with `-mod=readonly`. |
| `GOTOOLCHAIN` | `local`, or the build downloads the Go version that `go.mod` asks for. OpenTofu v1.13.12 asked for 1.27.5, and this spike needed `GOTOOLCHAIN=auto`. |
| Git credentials | For a private provider repository |

Through the job proxy: the `go` command and `git` use `HTTPS_PROXY`, so a
build job can reach the proxies only through the job proxy. Its allowlist
then needs `proxy.golang.org`, `sum.golang.org`, the Git host of each
provider and, with `GOPROXY=direct` or `GOPRIVATE`, the Git host of each
such module. The spike did not run a build through the stand-in proxy.

An offline or air-gapped team needs a module proxy inside its network
with every module of every provider version, a mirror of each provider
repository, `GOSUMDB=off` or `GONOSUMDB` with `go.sum` as the only check,
and a Go toolchain of the version that each provider asks for.

### Trust

| Guarantee | Release archive (today) | Build from source (route A) |
| --- | --- | --- |
| The author signs the artifact | Yes: `SHA256SUMS` with a GPG signature, keys from the registry | No: the author signs no source. A Git tag can move. |
| The dependencies are the ones the author used | Inside the binary that the author built | Yes, through `go.sum` and the checksum database, for the dependencies only, not for the provider module itself |
| The catalog fixes the provider source | Not applicable | Only with a pinned commit hash |
| The lock file records the hash | Yes: `.terraform.lock.hcl` | No: the fork treats a linked provider as unmanaged, with no lock entry. A product needs its own record. |
| A second party can check the build | No | Yes, if the build is reproducible. Two builds of `random` with `-trimpath` from two copies of the source gave the same SHA-256 (`a597224707c1368576d6...`). |

So route A loses the signature of the author and the lock file, and
gains a check by rebuild. The trust moves from the provider author to the
builder of the catalog.

### Cache

A provider build is a pure function of its inputs, so the key holds them
all: provider address, version, source commit, the hash of `go.sum`, the Go
version, `GOOS` and `GOARCH`, and the build flags. In route A the providers
link into the tool module, so the cache entry that a run uses is the whole
module: the tool version and the set of provider keys.

- Where: a store that the coordinator controls, addressed by the SHA-256
  of the module. Never in the job directory.
- Who writes: only the build job, under its own identity. A run job only
  reads, and checks the SHA-256 before it loads the module. A run job that
  can write the cache can put its code into the next job of another team.
- The compilation cache of wazero is a second cache, of native code. Its
  key is a SHA-256 of the module and the wazero version, and each entry
  has a CRC-32 (`internal/engine/wazevo/engine_cache.go`). A CRC finds
  damage, not a change by an attacker. A writer of that cache can run
  native code in the host process, outside the sandbox. So it must stay
  private to the host process of the runner, and no claim may write it.

### Providers that do not build for `wasip1`

All from the default branches, with one shared module cache:

| Provider | Commit | Version in changelog | Result |
| --- | --- | --- | --- |
| `null` | `58bbb43` | 3.3.2 | Builds, 37.4 MB |
| `local` | `366d0e2` | 2.9.1 | Builds, 38.0 MB |
| `tls` | `da83d51` | 4.4.2 | Builds, 40.7 MB |
| `time` | `da2af6a` | 0.14.2 | Builds, 37.7 MB |
| `external` | `a2c6395` | 2.4.2 | Builds, 37.5 MB, but it starts a program at run time, so it fails in the sandbox |
| `google` | `e0751db` | 8.13.0, not released | Builds in 131 s, 291.6 MB |
| `kubernetes` | `5ed67ab` | 3.6.0 | Fails: `moby/term` (`unix.Termios` and `unix.IoctlGetWinsize` are not defined on `wasip1`) |
| `helm` | `0e0a60f` | 3.3.0 | Fails: `moby/term`, `sirupsen/logrus` (`isTerminal`), `lib/pq` (`userCurrent`), `k8s.io/kubectl` (`unix.Umask`). Also `grpc/internal/transport` (`http2.TrailerPrefix` not defined), which fails natively too at this commit, so it is not a WASI cause. |
| `aws` | `2e4ba701` | 6.76.0, not released | Builds in 909 s, 1,716.9 MB |
| `azurerm` | `0c50f4d4` | 5.16.0 | Builds in 369 s, 440.3 MB |

The provider builds ran with the shared Go build cache of the agent
session (`GOCACHEPROG`) on, so their times may include cache hits. Take
them as lower bounds.

A provider that builds can still fail at run time: each one that calls a
cloud API must use an HTTP client with the hook of "Network". The spike
did not check the clients of `google` or `aws`.

### User configuration for each route

| Route | What the team or the operator configures |
| --- | --- |
| A, built-in catalog only | Nothing for providers. The operator picks the release. The team cannot add a provider. |
| A, providers of the team | For each provider: address, version, repository URL, module path and subdirectory, commit. `GOPROXY`, `GOSUMDB` or `GONOSUMDB`, `GOPRIVATE`. Git credentials for private repositories. The job proxy allowlist for the module and Git hosts. A fix of each version conflict in the one module graph. For Pulumi, the same for each plugin and for the Terraform provider under a bridged one. |
| A, air-gapped | As above, plus a module proxy and Git mirrors inside the network, and the Go toolchains. |
| B | What the tools need today: the registry or a provider mirror, the lock file and the package index of the language. Also the job proxy allowlist for them. |

## Route B: an emulator in the sandbox

Route B runs the unchanged Linux release binaries of the tools in a CPU
emulator that is itself a WASI module.

### Projects

| Project | Emulator | CPU translation | WASI needs | State |
| --- | --- | --- | --- | --- |
| `container2wasm` (`c2w`), commit `3f0f9be4` | Bochs (`ktock/Bochs` `a88d1f68`) for x86_64, TinyEMU (`ktock/tinyemu-c2w` `e4e9bd19`) for riscv64. Each runs a Linux kernel and the image as its root file system. | Interpretation of each guest instruction. Wizer (`04e49c98`) can snapshot the booted state into the module (`OPTIMIZATION_MODE=wizer`). | WASI preview 1. For the network, one listening socket (wazero `WithTCPListener`, Wasmtime `--tcplisten`), and the host program `c2w-net` (gvisor-tap-vsock) that connects to it and carries Ethernet frames (`--net=socket`). | Active. Its build files make the emulator with wasi-sdk 19 and binaryen 114. The programs `c2w` and `c2w-net` built here. |
| `qemu-wasm` (`ktock/qemu-wasm` `8604ed49`) | QEMU | TCG with a backend that makes Wasm code at run time | A host that compiles and links the new Wasm modules. Built only for emscripten in a browser (`c2w --to-js`). | No WASI build. A WASI preview 1 guest cannot make and start a new module. |

### What ran

- `c2w` built from source at `3f0f9be4`. The image `wasispike/tofu-random:1`
  is Alpine 3.20, the official tofu 1.13.12 binary, a packed mirror with
  the official `random` 3.9.1 archive, and the `random` configuration of
  "Method" (101 resources).
- The conversion needed three changes to the `c2w` build:
  - Debian 11 packages of `deb.debian.org` gave `404 Not Found` in the two
    stages that start from `rust:1.74.1-bullseye`. The fix: use
    `archive.debian.org` in those stages.
  - The build containers did not trust the CA of the HTTPS proxy of the
    agent session. The fix: put the CA bundle into each stage through a
    named build context (`--extra-flag --build-context=ccrca=...`). This is
    a need of this machine only.
  - The default assets tag `v0.8.4` does not exist upstream. The fix:
    `--assets` with the local checkout.
- The conversion took 724 s, partly with a warm build cache, and gave a
  module of 229.6 MB. The guest has 128 MiB of RAM (`VM_MEMORY_SIZE_MB`, the
  default), and Bochs emulates a Haswell CPU.
- The runner is `c2wrun`: wazero v1.12.0, the same configuration as
  `wasihost`, with a count of the WASI calls, a CPU profile, and the perf
  map of wazero (build tag `perfmap`).
- The guest stops at once with exit code 1 and no output when its
  standard input is at the end of the file. It runs when the standard
  input stays open.
- The guest clock is not wall time: Bochs runs with `ips=40000000` and
  `clock: sync=slowdown`, so the `time` command in the guest showed 366 s
  where the host measured 1,105 s. All times below come from the host. The
  guest wrote a marker line after each step, and the host stamped each
  line.

### Performance

The same steps as the benchmark of route A, one run, with `perf record` at
499 Hz on the host. Perf has a cost: the shell loop took 133.2 s in this
run and 110.9 s in a later run with no perf. So the route B times below
may be up to about 17% high.
`CHECKPOINT_DISABLE=1` in both. Native is the same image in Docker,
median of 3 runs.

| Step | Native | Route B | Route B / native | Route A (wasi) | Route B / route A |
| --- | --- | --- | --- | --- | --- |
| compile of the module, cold / from cache | none | 2.7 s / 0.6 s | | 66 s / 2 s | |
| boot to the first command | none | 8.0 s | | none | |
| `tofu version` | 0.05 s | 44.8 s | 900 | not measured | |
| `init` | 0.25 s | 131.6 s | 530 | 2.74 s | 48 |
| `plan` | 0.39 s | 364.9 s | 940 | 11.52 s | 32 |
| `apply` | 0.44 s | 480.9 s | 1,090 | 16.94 s | 28 |
| shell loop, 100,000 steps | 0.35 s | 133.2 s | 380 | | |

- `init`, `plan` and `apply` together take 977 s (16.3 minutes), against
  31.2 s in route A and 1.1 s native.
- Peak RSS of the host process: 809 to 888 MiB in the four runs under
  `measure`: 888 MiB for the full run (`version`, `init`, `plan`, `apply`
  and the loop, with no perf), 815 MiB for `echo hi`, and 809 and 816 MiB
  for the two runs of the shell loop. Route A: 1,258 MiB. Most of it is the module: the guest RAM is 128 MiB.
- The compilation cache is 68 MiB, against 1.1 GiB in route A. The emulator
  is small code. The image is data in the module.
- Not measured: the boot without the Wizer snapshot (`OPTIMIZATION_MODE=native`),
  because all runs used the snapshot.
- Not measured: the memory of each step, because the RSS is one peak for
  the whole run.

### Profile

Where the host CPU time goes, from `perf` with the perf map of wazero, on a
second build of the same module with the function names kept (`wasm-opt
-g`), for `init` and `plan`:

| Area | Share | Main functions |
| --- | --- | --- |
| Bochs instruction handlers | 41.2% | `MOV_GqEqM` 4.8%, `MOV_EqGqM` 3.0%, `MOV_GqEqR` 1.9%, many with under 1.2% each |
| Exit checks of wazero (`WithCloseOnContextDone`) | 22.2% | `afterGoFunctionCallEntrypoint` 9.0%, `check_module_exit_code_trampoline` 5.7%, `callWithStack` 5.1%, `FailIfClosed` 1.6% |
| Guest memory access, TLB, instruction cache | 14.8% | `read_linear_qword` 2.5%, `TLB_flushNonGlobal` 2.1%, `write_linear_qword` 1.7%, `readPhysicalPage` 1.1% |
| Dispatch loop | 8.3% | `cpu_loop` |
| Software AES | 2.7% | `AES_MixColumns`: Go uses AES instructions for the hash of its maps, and Bochs emulates them |
| Decode | 2.5% | `fetchDecode64`, `fetchImmediate` |
| Devices and timers | 0.3% | |
| WASI calls | under 0.1% | 264,096 `clock_time_get` and 37,420 `poll_oneoff` took 0.9 s in a run of 1,167 s |

About 1,300 functions share the rest. Each Bochs function call runs a
wazero exit check, and Bochs calls one handler for each guest instruction,
so the checks cost much more here than in route A. A check of that: the
shell loop took 110.9 s with the checks and 94.1 s without them
(`-noclose`). So the checks add 18% to the run time, and their removal
saves 15% of it. The asyncify code of `wasm-opt` is inside the
functions, so this profile cannot separate its cost.

### Fixes, with work to build on

| Cost | Share | Fix | Size | Base |
| --- | --- | --- | --- | --- |
| Exit checks | 22% of samples. Their removal saved 15% of the time of a shell loop. | Run without `WithCloseOnContextDone`, and end the host process at the deadline. One host process for each claim is necessary anyway. | S | Measured here with `-noclose` |
| Interpretation: handlers, dispatch, decode | 52% | Translate blocks of guest code to Wasm. The guest gives a block to a host function, the host compiles it with wazero and links it to the memory of the guest. This removes dispatch and decode, and makes registers into Wasm locals. | L | The TCG Wasm backend of `qemu-wasm`, and QEMU TCG itself |
| Dispatch between blocks | part of 8% | Turn on trace linking in Bochs. `c2w` turns it off with the note "causes out of bounds memory access". | M | `--enable-trace-linking` in Bochs |
| Memory access and TLB | 15% | User-mode emulation: no guest kernel, no page walks, no TLB. Linux syscalls go to code in the module. | L | QEMU user mode |
| AES | 3% | Emulate a CPU model with no AES instructions, so that Go uses its software hash. Not measured. | S | The `cpu: model=` line of `bochsrc` |
| Boot | 8 s for each run | Run all steps of a job in one boot, as this spike did. A Wizer snapshot is already in use. | S | `OPTIMIZATION_MODE=wizer` |
| Guest RAM | 128 MiB | A larger `VM_MEMORY_SIZE_MB` for large providers. `aws` needs more than 128 MiB. | S | A `c2w` build argument |

Only the translation to Wasm can close most of the gap to route A. The
other fixes together are worth about 25 to 40%. That is an estimate from
the shares above, not a measurement.

### Route A compared with route B

| | Route A: build for `wasip1` | Route B: emulator in the sandbox |
| --- | --- | --- |
| Speed, `init`, `plan` and `apply` of 101 resources | Measured: 31 s, 18 to 49 times native | Measured: 977 s, 530 to 1,090 times native. With a translation to Wasm, not known. |
| Memory | 1.3 GiB for each claim | 0.9 GiB for each claim, and a guest RAM of 128 MiB that large providers must raise |
| Tools and providers | A fork of OpenTofu, a rebuild of each provider, a fixed catalog. Pulumi YAML and Go only, size L each. | The unchanged release binaries, the official provider archive. Each language runtime of a Linux image, in principle. Not tested. |
| User configuration | A catalog, or a source mapping and Go module settings for each provider | As today |
| Signatures and lock file | Lost | Kept: `init` installs the official archive, as today. In this spike it came from a local mirror, which has no signature check. |
| Process start | None: `local-exec` and `external` fail | Inside the emulated Linux. Not tested. |
| Network | Host functions to the job proxy, a hook in each HTTP client | Not tested. `c2w` uses a listening socket and `c2w-net`. A product needs host functions to the job proxy instead (M). |
| Isolation | The Wasm runtime and 4 host functions | The same Wasm runtime and the WASI calls. The emulator and the guest kernel run inside the sandbox, so a bug in them stays inside it. |
| Engineering | M to L, and ongoing for each tool release and each provider | S for the quick fixes, L for the translation to Wasm. No work for each tool release or provider. |

## Work for each route

Sizes: S is days, M is weeks, L is months, for one person.

| Item | Size | Notes |
| --- | --- | --- |
| OpenTofu fork for `wasip1`, kept current with each OpenTofu release | M, then S for each release | 17 files and 5 third-party packages in this spike. Upstream may accept the build tags. |
| Provider catalog: linked providers, one module graph, one build per release | L, and ongoing | Each provider is a rebuild. `aws` alone gives a module of 1.7 GB. |
| Network: host functions, guest hook, a patch for each HTTP client that does not use the hook | M | Security code: a hostile-case table for each layer. |
| Coordinator kind: one host process for each claim, limits of the operating system, the job proxy, the handoff | M | The launcher contract needs a change: no step is a process in the sandbox. |
| Add wazero as a dependency | S | Needs the approval of the owner. |
| Wasmtime instead of wazero | M | Needs a Rust program or cgo. It gives fuel, epochs and `wasi-sockets`, but Go has no `wasip2` target. |
| Pulumi CLI with Pulumi YAML | L | Port of the CLI, plugin start in process, linked language host and providers. |
| Pulumi CLI with Go programs | L | The YAML work, plus an SDK port and a build of the program on the host. |
| Pulumi CLI with Python, Node.js, .NET or Java | Not known | No WASI build of the runtime or of the gRPC library of the SDK. |
| Provider source mapping, build job, cache that only the builder writes | M | See "Getting providers and plugins". |
| Route B: exit checks off, one boot for each job, CPU model, guest RAM | S | The removal of the exit checks saved 15% of the time of a shell loop. |
| Route B: network through host functions, an image cache, the runner kind | M | Security code, as for route A. |
| Route B: translation of guest code to Wasm through the host | L | The only fix that can close most of the gap to route A. Base: `qemu-wasm`, QEMU TCG. Prototype first with a time box (M). |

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

10. Providers: `provbuild/run.sh` clones the default branch of each
    provider of "Providers that do not build for `wasip1`", builds it with
    `GOOS=wasip1 GOARCH=wasm go build -trimpath`, and writes
    `provbuild/results.txt`. Two builds of `random` from two copies of the
    source give the same SHA-256.
11. Go toolchain: `GOOS=wasip1 GOARCH=wasm go build -o bin/go.wasm cmd/go`
    (and `cmd/compile`, `cmd/link`), then `bin/wasihost` with a copy of
    `GOROOT` as the directory: `go version`, `go env`, `go build`. The
    compiler alone: write `gojail/one/one.go` (one function, no imports),
    then `bin/measure bin/wasihost -dir gojail -cache cache -env HOME=/
    -env GOROOT=/goroot bin/compile.wasm -p one -o /tmp/one.a /one/one.go`.
12. Registry and module proxy: `curl -s https://registry.opentofu.org/v1/providers/hashicorp/random/3.9.1/download/linux/amd64`
    and `curl -s https://proxy.golang.org/github.com/terraform-providers/terraform-provider-random/@v/v3.9.1.info`.
    The files of `grpcio` 1.86.1: `curl -s https://pypi.org/pypi/grpcio/1.86.1/json`,
    then count the entries of `urls`.
13. Pulumi Go program: `cd pulumigo && GOOS=wasip1 GOARCH=wasm go build .`.
14. Route B: build `c2w` and `c2w-net` from `container2wasm` `3f0f9be4`,
    and build the image `routeb/ctx` as `wasispike/tofu-random:1`. Write the
    `c2w` Dockerfile with `c2w --show-dockerfile`, make the changes of
    "What ran", then
    `c2w --assets src/container2wasm --dockerfile Dockerfile.c2w.ca --extra-flag "--build-context=ccrca=routeb/ca" wasispike/tofu-random:1 routeb/tofu-random.wasm`.
15. Route B run: `bin/c2wrun -cache cache routeb/tofu-random.wasm sh -c "$(cat routeb/guest2.sh)" < <(sleep 3600) | routeb/stamp.sh`.
    Add `-noclose` for no exit checks. For the profile, build `c2wrun` with
    `-tags perfmap`, use `wasm-opt -g` in the Dockerfile, and run under
    `perf record -F 499`.

## Verdict

**Route A: succeeds in part. Route B: succeeds, but is too slow now.**

- Route A, OpenTofu: succeeds. `init`, `plan` and `apply` with the real
  providers `random` and `http` ran fully inside the sandbox, with state on
  a remote HTTP backend and every connection through the job proxy, and
  with no process start for user code. It needs a fork of OpenTofu, a
  rebuild of each provider into one module, and a hook in each HTTP client.
  It is 18 to 49 times slower than native in wall time (a full run of 21 to
  31 s against under 1 s), with about 2 s of start for each command, 66 s of
  compile once for each new module on each host, and about 1.3 GiB of
  memory against about 0.1 GiB.
- Route A, providers: the release cannot get them from the registry. Each
  one needs a source mapping, a build with the Go module proxy settings,
  and a cache that only the builder writes. The signature of the author and
  the lock file go away. 8 of 10 providers tried build for `wasip1`
  (`aws` gives a module of 1.7 GB, `azurerm` 440 MB), `external` fails at
  run time, and `kubernetes` and `helm` fail to build.
- Route A, Pulumi: the CLI does not build for `wasip1`. YAML and Go have a
  route of size L each. Python, Node.js, .NET and Java fail now: no WASI
  build of the runtime or of the gRPC library of the SDK.
- Route B: succeeds, but is too slow now. `container2wasm` ran the
  official tofu binary and provider archive with no change, and kept the
  signatures, the lock file and today's user configuration. `init`, `plan`
  and `apply` of 101 resources took 16 minutes, 530 to 1,090 times native
  and 28 to 48 times route A. The profile puts 52% of the time in the
  interpreter, 22% in wazero exit checks (their removal saved 15% of
  the time of a shell loop) and 15% in guest
  memory access. Only a translation of guest code to Wasm (L) can close
  most of the gap.
- Recommendation: work on the speed of route B first, with a time box:
  the quick fixes (S), then a prototype of the translation to Wasm (M). Route B
  has one problem, its speed. The problems of route A are in its
  structure. Use route A for a fixed catalog of OpenTofu providers only if
  the prototype fails.
- What is missing for a product on either route: a fourth isolation kind
  in the runner, a launcher contract for a sandbox, limits of the
  operating system around the runtime, and network through host functions
  to the job proxy.
