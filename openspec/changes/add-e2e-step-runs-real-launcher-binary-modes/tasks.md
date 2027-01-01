## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests and build

- [ ] 1.1 Write failing tests for the static build, strict flags with exit code 64, copy mode and both helper modes. The original check required `TestStaticBinary` to fail on main.
  - On `4df5363f2`, `TestBinaryFlags` rejects malformed run and copy flags with exit code 64. `TestBinaryHelpers` checks the OpenTofu and Git helpers (#5645). `TestBinaryCopy` checks the first copy, a failed replacement and a retry (#5809). All three pass in `cmd/dustpan-launcher/binary_test.go`.
  - `TestStaticBinary` passes in `cmd/dustpan-launcher/static_test.go` (#5735). This result does not establish a failure on the earlier main.
  - On `859524637`, all eight cases of `TestBinaryHelperModeSelection` failed. The binary selected proxy or forward before it checked the link name. The test now checks the refusal of each operation through both credential helpers, the step child and the sweep helper. The original static build failure remains unverified.
- [ ] 1.2 Write failing tests for run order, exit 0, exit 65, handoff channels, URL checks, default dirs in pkg/launcher/launcher_test.go. Check: TestLauncherRunOrder fails on main
- [ ] 1.3 Write failing tests for credentials, timeouts, masking and secrets directory in pkg/launcher/volume_test.go. Check: TestLauncherCredentials fails on main
- [ ] 1.4 Wire cmd/dustpan-launcher to the four modes with no new logic in cmd. Check: TestLauncherParseUsage
- [x] 1.5 Verify the release build and the static and dependency checks for `cmd/dustpan-launcher`. The Makefile target `build-launcher` sets `CGO_ENABLED=0` and embeds `main.version`. `TestStaticBinary` checks the ELF machine and the absence of `PT_INTERP` and `PT_DYNAMIC` on Linux amd64 and arm64. On `4df5363f2`, `TestLinkedDependencies` in `deps_test.go` passed. With a temporary Go overlay that imported `github.com/jackc/pgx/v5/stdlib`, it rejected both that driver and `database/sql`. It passed again without the overlay.
  - The dependency check now covers Linux amd64 and arm64 on each host. On amd64, a temporary Linux arm64 file that imported `database/sql` passed the old check. The arm64 subtest rejected it. Both subtests passed after removal.
- [ ] 1.6 SECURITY. Build the secrets directory guard in the NEW file pkg/launcher/secretsdir.go: it checks tmpfs or ramfs backing, mode 0700 for the directory and mode 0600 for files. Check: TestSecretsDirGuard
- [ ] 1.7 SECURITY. Write a hostile test in the NEW file pkg/launcher/secretsdir_test.go that points the secrets directory at a disk path and at a path with a wrong mode, and checks that the launcher refuses before any step starts. Check: TestSecretsDirRefusesHostilePath
- [ ] 1.8 SECURITY. Build the masker in pkg/launcher/mask.go (StreamMasker, Add at line 68): it replaces each secret of 4 or more bytes with [masked], also when the secret crosses a chunk end. Check: TestStreamMaskerChunkEnds
- [x] 1.9 SECURITY. Write a hostile test in the NEW file pkg/launcher/mask_split_test.go that sends a secret split over two and over three chunks straight to StreamMasker and checks that the output holds [masked] only. Check: TestStreamMaskerSplitSecretHostile
  Commit `fe323bcac` added the test. It passed at `39dae46cb` for all 18 two-chunk splits and 108 three-chunk splits. It checks for no output before the last chunk and only `[masked]` after close.

## 2. Side effects (computed from main)

- [x] 2.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 3. Definition of done

- [ ] 3.1 Add the launcher docs page in the NEW file docs/guides/launcher.md. Check: make docs-lint
- [x] 3.2 Run mode tests on amd64 and arm64 builds and the license check. Check: make licenses
  At `39dae46cb0df6dd25bf7f9688e9c38aa8d4ed301`, `make licenses` passed.
  The local Linux amd64 run and the coordinator's native Linux arm64 Docker run used Go 1.27.5 and UID 1000.
  Both ran the same mode and build tests in `./cmd/dustpan-launcher`. Each passed 34 top-level tests (67 including subtests) with zero skips or failures.
- [ ] 3.3 Usability check: BLOCKED by the sibling part 3 change, which adds the real runner e2e step and the route and credential kind for it. Check: BLOCKED by add-e2e-step-runs-real-runner.
- [ ] 3.4 Run make check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
