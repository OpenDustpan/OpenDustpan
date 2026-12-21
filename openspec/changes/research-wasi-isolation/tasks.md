## 1. Record the spike

- [x] 1.1 Build OpenTofu v1.13.12 for `wasip1`. Run `init`, `plan` and `apply` with the `random` and `http` providers in wazero. Measure native against WASI, and try the Pulumi CLI. Check: `results.tsv` has 120 runs with exit code 0.
- [x] 1.2 Write `docs/spikes/wasi-isolation.md` with the method, the numbers, the work for each route, the steps to reproduce and the verdict. Check: `make docs-lint` passes.
