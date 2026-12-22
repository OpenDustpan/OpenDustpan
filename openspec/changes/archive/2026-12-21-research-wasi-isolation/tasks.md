## 1. Record the spike

- [x] 1.1 Build OpenTofu v1.13.12 for `wasip1`. Run `init`, `plan` and `apply` with the `random` and `http` providers in wazero. Measure native against WASI, and try the Pulumi CLI. Check: `results.tsv` has 120 runs with exit code 0.
- [x] 1.2 Write `docs/spikes/wasi-isolation.md` with the method, the numbers, the work for each route, the steps to reproduce and the verdict. Check: `make docs-lint` passes.
- [x] 1.3 Add "Getting providers and plugins". Build 10 providers for `wasip1`, and try the Go toolchain in wazero. Read the registry and the Go module proxy for the source of a provider. Check that a provider build is reproducible. Check: `provbuild/results.txt` has 10 lines.
- [x] 1.4 Add "Pulumi languages": a verdict for Go, Python, Node.js, .NET, Java and YAML. Base it on the `wasip1` build of the Go SDK, the package registries and the runtime documentation. Check: the table has 6 rows.
- [x] 1.5 Add "Route B" with `container2wasm`, compare it with route A, and give a verdict for each route and a recommendation. Check: `make docs-lint` passes.
- [x] 1.6 Run route B. Convert the image with `c2w`, and run `init`, `plan` and `apply` in wazero. Profile with `perf` and the perf map of wazero, and measure the exit checks. Check: the note has the step times, the profile table and a verdict for route B.
