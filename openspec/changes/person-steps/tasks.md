## Human run-throughs (paired with agent pre-runs in the changes)

Each change below holds the agent pre-run with the transcript as evidence. Run the step here
only if the transcript leaves doubt; most need no second pass. Tick each task when done.

- [ ] 4.1 Run usability check of the user path and fix error help text. Check: Developer completes create to write-back run from docs page alone, verified with access token on `GET /api/dustpan/v1/namespaces/{namespace}/units?reference=`; BLOCKED by NEW jobs routes for job calls. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run usability check of the runner operator path. Check: Runner operator completes poll and heartbeat from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Usability check Check: a developer completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Do the usability check: an operator completes a move from the docs page alone. Check: Each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.8 Run usability check Check: Developer completes the path from the docs page alone, each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.6 Run usability check Check: Developer completes the path from the docs page alone, each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check Check: A runner operator completes pool and token work from the docs page; each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check from the docs page. Check: Persona follows the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check Check: a runner pool administrator completes the path from docs/guides/job-proxy-pool-settings.md alone. A person's step.
- [ ] 4.3 Run the usability check of the freeze path. Check: Namespace administrator completes the path from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run the usability check from the docs page alone. Check: An embedder runs the suite on a new adapter from the page. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Usability check: a person who reads only the guide sets the setting, makes a stack, lists its rule, saves a collection rule, hits the 409 and the 400 of the error table, and finds each fix by the one command that the error names. A person's step. Check: each error names one command. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check. Check: The persona completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run a usability check of the docs page, with each error naming one command. Check: The persona follows the page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check for errors and help commands. Check: Persona completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.4 Run the usability check. Check: The persona completes the path from the docs page and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Confirm wiring, route actions, e2e step, docs page and usability check. The path uses the existing route /api/v2/workspaces/{} (declared in the route table of its adapter package (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` then writes internal/api/apidesc/openapi.json; never edit it by hand), adapter in internal/api/tfe/workspaces.go) and the access token of a Developer. Check: The persona follows the docs page alone from setup to tofu plan with an access token, and each error names the one command that helps. A person's step. Confirmed by: CI (the agent writes the e2e test).
- [ ] 3.3 Usability check: the developer finds the reason of a refusal from the docs page alone. Check: each error row names `GET /api/v2/workspaces/{id}/state-versions` or `tofu show -json plan.tfplan`. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.3 Run usability check of the history and audit path via `ANY /api/v2/workspaces/{}/state-versions` and `ANY /api/audit/entries` with an access token. Check: Developer completes history check from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.3 Usability check with a site administrator. Check: The persona completes the path from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 2.3 Run usability check of full run page path and record the result in NEW file docs/console/run-page-usability.md. Check: Developer completes timeline, log, diff and approval from docs page alone. A person's step.
- [ ] 4.2 Usability check of the full create path Check: Developer completes catalog to unit path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check of the rule list and refusal path. Check: Namespace administrator completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.2 A person's step: add `make docs-commands-check` to a job of `.github/workflows/e2e-nightly.yml` (docs-commands-run-in-tests 3.2). Check: a nightly run shows the target and passes. A person's step. Workflow patch: in the `e2e-binary` job, after the step `End-to-end suite with the server binary`, add a step `- name: Docs commands` with `run: make docs-commands-check`. The target sets `E2E_DOCS_COMMANDS=1` itself, so the step needs no `env`. No route: the test runs the target `make docs-commands-check` only.
- [ ] 3.3 Run the usability check of the copied commands from a clean work directory. Check: Operator completes the install path from the docs page alone and each error names `make docs-commands-check`. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check of full path Check: Developer completes compare and promote from docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.4 Run the usability check of the user path. Check: A Developer completes create, warning, approval, and destroy from the docs page alone with each error naming one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run the usability check Check: A developer completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Usability check with namespace administrator and recorded errors. Check: Persona completes sink to signed delivery from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run a usability check of the audit read path. Check: the persona completes the path from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Usability check: the site administrator completes the path from the docs page alone, and each error names its one command. Check: the check is recorded in the pull request. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run the usability check of the failure path. Check: A Developer finds the failed unit from the docs page alone and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run usability check of the full publish and install path. Check: Namespace administrator completes publish and tofu init from the docs page alone; each error names its one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.3 Usability check: the operator finds who ran each sweep from the docs page alone. Check: the check is recorded in the pull request. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Usability check: an operator finds the built-in principals and their grants from the page `docs/guides/principals-and-groups.md` alone. Check: the check is recorded in the pull request. A person's step.
- [ ] 3.1 Usability check: an operator finds who ran each of these sweeps in the audit log from the entry alone. Check: the check is recorded in the pull request. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.1 Usability check: an operator follows `docs/guides/install.md` alone, pulls the image by tag and by digest, makes the two Secrets and installs the chart on a cluster. Check: the steps in the pull request. A person's step.
- [ ] 4.4 Run the usability check. Check: Persona completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.4 Check the usability of the page. Check: The developer completes the job start path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.2 Run the usability check from the docs page alone. Check: The Operator completes the path from the docs page and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Usability check from the docs page alone Check: A Developer completes both cases from the docs page alone, and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.4 Run usability check of user path. Check: Developer completes plain apply and reads holder from docs page alone; each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.3 Run a usability check and record where the path costs time. Check: The persona reaches both CLI runs from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Usability check of the failed-run path. Check: an Operator reruns from the docs page alone, and each breach in the job summary names `gh run view <run-id>`. A person's step (after the workflow patch is applied). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.6 Run usability check and full check. Check: Developer follows docs/guides/output-sharing.md alone and each error names its one command; `make check` passes with zero findings. A person's step. Confirmed by: CI (the agent runs the fast checks only).
- [ ] 4.3 Run the usability check of the confirm path. Check: the persona completes the confirm from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Complete usability check. Check: Persona completes plan from docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.4 Run usability check Check: Namespace administrator completes path from docs page alone; each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 5.3 Usability check: an operator follows `docs/reference/journaling.md` alone, turns journaling off with `DUSTPAN_DISABLE_PULUMI_JOURNALING=true`, restarts, and a `pulumi up` saves checkpoints. Check: `TestPulumiJournalingBothModes` covers the off run with that variable; the pull request body records the walk of the page. A person's step.
- [ ] 4.2 Run the usability check for the drift path. Check: Developer completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check of the read of the limits from the docs page alone. Check: A namespace administrator reads the limits from the docs page alone; the error of a missing grant names its one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check of the install path under the slug. Check: Namespace administrator completes publish and tofu init from the docs page alone; each error names its one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Complete usability check of the review path. Check: Developer completes the review path from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check of rolling replace path. Check: Operator completes replace from existing high availability guide alone with clear version error. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check from the docs page alone. Check: The person completes the path from the docs page alone and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Do a usability check of the ordered apply path from the guide alone. Check: A Developer follows the guide alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.3 Run the usability check of the discovery path. Check: Runner operator completes discovery from the docs page alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 2.4 Run the usability check from the docs page. Check: A developer completes the path from the docs page alone and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.1 Run a usability check of the full path from the docs page. Check: A runner operator completes the full path from the docs page alone with an access token for pool work and a runner token for ANY /runner/v1 through the existing gates. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] runner-poll-skip-metric 2.3. Usability check: an operator finds the counter from the docs page alone. Check: Manual walk of the docs page. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 3.2 Usability check: a runner operator completes the join from docs/guides/runner-pools.md alone, and each error names its one command. Check: Manual walk-through recorded in the pull request body. A person's step.
- [ ] 4.3 Run usability check of the guide Check: Embedder completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check. Check: a Developer finds the banner and the token that ends from the page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.4 Run the usability check. Check: a Developer finds the ended token and the audit reason from the guide alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.4 Run usability check of the operator path. Check: Operator reads the path alone and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check. Check: Developer completes the path from the docs page alone. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.4 Run the usability check Check: persona completes the path from the docs page alone; each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check of the path. Check: Developer follows the docs page alone and names the one command that explains a skipped start. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).

- [ ] 5.2 From `runners` task 5.2. Use only `docs/guides/runner-pools.md` to explain why a job stays queued and which label to add. Check that the TFE agent token error gives the recovery command. Record the walk in the pull request.

- [ ] change-hold 3.3 (#4843). As the on-call operator, follow only [the runner guide](../../../docs/guides/runners.md#a-change-with-no-proof-of-completion). Find the hold, check the process and provider state, decline once, then release when safe. Verify the audit reason, a denied release and that each error names a useful command. For a deleted unit, verify the deletion time and that release leaves it deleted. See the [agent transcript](../change-hold/usability.md). A person's step.

## Strictly human (needs a person, no agent counterpart)

- [ ] 1.1 A person's step: confirm that the regen GitHub App, whose token `.github/workflows/auto-regen-push.yml:103` mints, has the permission Actions read and write. The token step of task 1.2 fails with a clear error when it does not. When it does not, stop and report it to the PM: a person with access to the settings of the App adds the permission. Record the result in the pull request body. Check: the pull request body states the permission of the App. The cloud agent cannot push .github/workflows. Write the full diff of the workflow file in the pull request description under the heading 'Workflow patch (apply locally)', and leave the PR as a draft. Confirmed by: A person's step.
- [ ] 4.3 Run the usability check of the maintainer section: a maintainer who has only the page names the steps that follow a tag push, finds the draft, reads its five files, publishes it, and knows what to do after a failed draft job. Check: the pull request body of A records the walk-through with the commands that it used, run against the fake `gh` of the test (the real draft needs a tag, which no one makes). A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Mark the change `approval-defaults-take-effect-live` stale in its own pull request (its premise is false on main). Check: that pull request exists. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 0.1 A person's step: for each open PR that touches `pkg/store/`: merge, close as stale, or mark "port with branch mode". Check: a table of the 23 PRs and their outcome in STATE.md. Confirmed by: A person's step (the lead triages the open store PRs).
- [ ] 2.3 A person's step: the product manager, not a pull request of this repository: list the workflow patch for `.github/workflows/release.yml` in the workflow-patches list of the product repository and send the Droid computer `dustpan` the brief for the pull request over `droid computer ssh dustpan`. Check: the list has the entry, and the brief names this change, the upload script on main, the branch and the three rules (never merge, never arm auto-merge, noreply email). Written by: release-tag-archives 2.3.
- [ ] 4.1 SECURITY. The Opus security review (rev2) covers the exact head of the pull request: the pins, the permissions, the job order, the guard, the actor step and the environment form of the tag, with the table of mutations. A new push needs a new verdict. Do not queue the pull request before the review says CLEAN on the exact head. Check: the review comment names the head sha and the verdict CLEAN, and lists each layer with its test. Written by: release-tag-archives 4.1. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 (agent pre-run done, a person is still due) Agent pre-run (human run-through in person-steps (two-disjoint-claims 4.3)): Run usability check. Check: Developer completes the path from the docs page alone. Record the transcript in the pull request body. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Agent pre-run (human run-through in person-steps (run-all-in-ci-team 4.3)): Run the usability check from the docs page alone. Check: The person completes the path from the docs page alone and each error names one command. Record the transcript in the pull request body. Record the walk in the pull request body (`.github/pull_request_template.md`).

- [ ] 3.5 From `fresh-auth-enabled-setting` task 3.5. Usability check from the docs page alone. Check: Site administrator turns the setting on and off from the docs page. A person's step.
- [ ] 3.4 From `launcher-helper-socket` task 3.4. Usability check. A person who knows only the docs saves a profile with `exports.files` from docs/reference/profiles-api.md, and reads in the guide what a tool step gets today. Record in the PR body each step where the path costs time or surprises the person, and each error with its one command. Check: the PR body holds the record.
- [ ] 0.4 From `launcher-step-user` task 0.4. Record the capability sets of a non-root pod that adds only `SETUID` and `SETGID`. Nobody has run this check as it is written here. It needs Linux with cgroup v2, Docker, `kind` and `kubectl`. An earlier try on a host with cgroup v1 failed, because the kubelet refuses to run there. Commands:

  ```sh
  kind version
  kind create cluster --name step-user --wait 120s
  kubectl --context kind-step-user apply -f - <<'YAML'
  apiVersion: v1
  kind: Pod
  metadata:
    name: caps
  spec:
    restartPolicy: Never
    containers:
      - name: caps
        image: busybox:1.37
        command: ["grep", "-E", "^(Cap|NoNewPrivs)", "/proc/self/status"]
        securityContext:
          runAsNonRoot: true
          runAsUser: 2000
          runAsGroup: 2000
          allowPrivilegeEscalation: false
          capabilities:
            drop: ["ALL"]
            add: ["SETUID", "SETGID"]
  YAML
  kubectl --context kind-step-user wait --for=jsonpath='{.status.phase}'=Succeeded pod/caps --timeout=120s
  kubectl --context kind-step-user logs caps
  kubectl version --context kind-step-user
  kind delete cluster --name step-user
  ```

  Expected, not verified: `CapInh`, `CapPrm`, `CapEff` and `CapAmb` are `0000000000000000`, `CapBnd` is `00000000000000c0`, and `NoNewPrivs` is 1. RFC 144 records `CapEff` 0 and `NoNewPrivs` 1 for a similar pod on kind v0.33.0. With these values, a launcher with a step user ends with `ExitSandbox` on Kubernetes, and ADR 136 decision 2 does not change. If `CapEff` is another value, report it to the PM before a change of ADR 136 decision 2. That change goes to the owner. Check: the PR body holds the lines, the kind version and the Kubernetes version.
- [ ] 4.4 From `launcher-step-user` task 4.4. Usability check: a runner operator follows only `docs/guides/runner-step-user.md` and sees `runAs` in the job API. Check: the PR body records where the path costs time. Open: a person does the usability check.
- [ ] 4.5 From `launcher-namespace-sweep` task 4.5. Usability check: a runner operator follows docs/guides/step-process-cleanup.md and finds the mode of a step with the `curl` command of the page. Record where the path costs time in the pull request body. Check: the pull request body has the record.
- [ ] 4.2 From `launcher-coordinator-step-user` task 4.2. SECURITY. Read the capability lines of `/proc/self/status` under gVisor. Nobody has run this check. It needs Linux with cgroup v2, Docker and `runsc` as a Docker runtime. Commands:

  ```sh
  runsc --version
  docker run --rm --runtime=runsc --cap-drop=ALL --cap-add=SETUID --cap-add=SETGID \
    --security-opt=no-new-privileges busybox:1.37 \
    grep -E '^(Cap|NoNewPrivs)' /proc/self/status
  ```

  Expected, not verified: `CapPrm` and `CapEff` are `00000000000000c0` (`CAP_SETUID` and `CAP_SETGID`), `CapAmb` is `0000000000000000`, and `NoNewPrivs` is 1. Record `CapBnd` only: the launcher does not check it. An old version of `runsc` may write no `CapAmb` or no `NoNewPrivs` line. The launcher then ends with `ExitSandbox` (67). If a line is absent or another value, report it to the PM with the version. Check: the PR body holds the version of `runsc` and the lines, or the absent line.
- [ ] 4.4 From `launcher-coordinator-step-user` task 4.4. Usability check: a runner operator follows only “The step user of a machine runner” in `docs/guides/runner-step-user.md`. Check: the PR body records where the path costs time.
- [ ] 5.1 From `launcher-coordinator-step-user` task 5.1. A person with access to `OpenDustpan/dustpan-runner` files the follow-up there (Q1, lead, 2026-12-06). It holds:
  - The flag `--step-user <uid>:<gid>`, `runner.CheckStepUser` at the start, a log line with the effective value (also "none"), and the fill of `SandboxSpec`.
  - A sandbox adapter that gives exactly the capability rule of `launcher-step-user`.
  - The release with `step-user-refused`, or `launcher-exit` and the exit code of the launcher.
  - The process and the Kubernetes coordinators: the no-step-user drop of the mode `run` (task 0.3).
  - Test rows for a failed release (Q4): (a) after a failed release, the coordinator sends no renewal of the claim; (b) the claim ends at the expiry of its lease, and the next poll takes it over; (c) the record is `durable.Operation.Expiries` plus one coordinator log line with the reason.
  Check: the PR body links the follow-up, or names the person who files it.
- [ ] 3.3 From `job-record-token-claims` task 3.3. Run usability check of the namespace administrator path: a person reads the docs page, sets one protected branch with the commands of the page, starts two jobs and reads the flag of each. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text.
- [ ] 3.3 From `access-facts-token-claims` task 3.3. Run usability check of the namespace administrator path: a person reads the docs page, stores the example limit, runs a job from each kind of ref and reads the decision record of the refusal. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text.
- [ ] 3.3 From `concurrent-applies-merge-tfe` task 3.3. Run usability check of developer path: a person reads the docs page, copies each command and runs it against the e2e test server, on the routes ANY /api/v2/workspaces/{}/state-versions and ANY /api/v2/state-uploads/{}/{}, with the job token of a runner job as the credential at create and the capability in the upload URL as the credential at the upload. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text. The result goes into the pull request body; the task fixes a gap in docs/guides/concurrent-applies-merge.md.
- [ ] 4.2 From `person-delegates-dusty` task 4.2. Run the usability check of the delegation path from the docs page alone. Check: a person completes create, list, read, renew and revoke, and each error names the one command that helps.
- [ ] 5.2 From `job-proxy-sandbox-isolation` task 5.2. Follow-up in `OpenDustpan/dustpan-runner`, which a person with access files: the `gvisor` adapter (then the `firecracker` adapter, after Q3) of `runner.Sandbox` with the namespace, the one link, the one route, the drop table of "The drop mechanism", `ProxyEnv` in `Start`, and the call site of `NewCoordinator` for each pool that allows `gvisor` or `firecracker`. Waits for Q1 and Q2. Check: this change's issue links the follow-up issue.
- [ ] 2.2 From `operation-job` task 2.2. Usability check: an operator follows only the section "The pod of an operation" in `docs/guides/runners.md`. The operator reads and sets `podCheck` with the commands of the section, and says for each refusal what to do. No user can start a job in this pod yet, so the operator causes no refusal of a pod. The page is in `docs/commands-pending-pages.txt`, so `make docs-commands-check` does not run its commands: move the page to `docs/commands-checked-pages.txt` and run the target, or run each command of the section by hand. Check: the PR body records where the path costs time, and the result of each command.

## Agent steps that wait for a capability that is not on main

An agent runs each step below when the capability lands. A person does not run it.

- [ ] 4.1 Add an e2e step with the real CLI over TLS in the existing file e2e/break_glass_test.go (extend it). It calls the NEW route POST /api/dustpan/v1/break-glass/accounts/{id}/rotate and the NEW disable route with an access token of a site administrator. No route: the test waits for the NEW routes and calls no route of main only. It needs passkey sign-in for local users, which is not on main. Check: The steps pass on sqlite and postgres: a refused disable, an atomic rotation and a refused restore. Written by: keep-two-working-break-glass 4.1.
- [ ] 4.2 Ship the docs page and run its commands as written. Check: The docs test runs each command. Written by: keep-two-working-break-glass 4.2. Record the walk in the pull request body (`.github/pull_request_template.md`).

## Archived origin (tick here with evidence; the change is closed)

- [ ] 4.2 Run usability check of the agent-block read path. Check: Persona completes the user path from the docs page alone, and each error names the one command that helps. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check and make check. Check: Usability check: the Operator completes the path from the docs page alone using /api/dustpan/v1/backups with an access token; each error names its one command (`opendustpan backup`); make check with zero findings. A person's step. Confirmed by: CI (the agent runs the fast checks only). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run the usability check Check: a namespace administrator completes the path from docs/guides/job-proxy-rules.md alone. A person's step.
- [ ] 3.4 In docs/guides/ldap-sign-in.md, usability check: a person follows the guide alone against the test directory and signs in. Each error they cause names the setting or the one command that helps. Check: the steps and the errors are in the pull request description. A person's step.
- [ ] 4.1 Run the usability check for the local path. Check: A developer completes the run from the docs page alone; each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run the full check, and the usability check from the docs page alone. Check: `make check` with zero findings. A person's step. Confirmed by: CI (the agent runs the fast checks only). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Usability check from the docs page alone Check: each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.1 Tag a release candidate in CI, pull both references by digest, run `helm install` from the default registry, and check that an Operator completes the install page alone and each error names one command. Check: The CI run passes, the digests match, `make docs-lint` is clean and `make check` reports zero findings. Confirmed by: A person's step (after the workflow patch is applied). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 2.4 Move golang.org/x/crypto in go.mod from the pseudo-version to the tag v0.59.0 on or after 25 November 2026, with the owner's word (ADR 379 decision 3) and a clean make vuln. Check: `go list -m golang.org/x/crypto` shows v0.59.0. A person's step. Owner approved 2026-11-21, explicitly not blocking for agents; run on or after 2026-11-25.
- [ ] 4.1 Run definition of done for this part: wiring of both NEW Make targets and usability check from test output; route, e2e install step, and docs page are BLOCKED by part 2 container image and install docs work Check: BLOCKED by part 2 container image, install test route and docs page; `make check` with zero findings. A person's step. Confirmed by: CI (the agent runs the fast checks only). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.2 Run wiring, route with authorization actions, docs page and usability check. Check: `make check` with zero findings. A person's step. Confirmed by: CI (the agent runs the fast checks only). Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Run usability check from the docs page alone Check: an Operator completes the matrix from docs/guides/backup-restore-upgrade.md alone and each error names the one helping command. A person's step.
- [ ] 3.5 Usability check from the docs draft. Check: The persona completes the path and each error names one command. A person's step. Record the walk in the pull request body (`.github/pull_request_template.md`).
- [ ] 4.3 Usability check from the docs page of backup-fence-target-writes-attempt. Check: an Operator completes the path from docs/guides/several-instances.md alone (start a backup, check it, read the target layout and the cleanup step) and each error names the one command that helps. A person's step.
- [ ] 4.3 Usability check from the docs page of add-job-session-paths-runner-2 (docs/reference/runner-api.md) Check: Each error names one command that helps. A person's step.
- [ ] 3.3 Usability check from the docs page of 130-138-runner-pools-management. Check: the persona lists the pools with one command and each error names one command. Known gap from the agent pre-run: the second half fails for 403 and 404: the CLI prints only the server message; the CLI adds a hint only for 5xx, internal/cli/collection.go:440 / :307. A person's step.

## Move staged workflows into place

The staging directory `.github-workflows-staging/` is removed. Only a Claude cloud session cannot push to `.github/workflows/`; a local session changes the workflows there directly. The workflow tasks of each change now name `.github/workflows/`.

- [x] Move `ci.yml` into place. The changes of ci-service-container-s3-suite that were not live (the timeouts of the bucket step and the skip check of the S3 suite step) are in `.github/workflows/ci.yml`. ai-pr-links-spec-ready-change 2.3 was not in the staged copy and stays open in that change.
- [x] Move `release.yml` into place. Done in the change that replaces the release scripts with `cmd/release` (release-tag-archives 2.4).
- [x] auto-regen.yml, auto-regen-resolve.yml, nightly-perf.yml and upgrade-test.yml: the repository held no staged copy of them. Their tasks (fix-auto-regen-push-and-resolve-starvation 1.2 and 1.3, nightly-load-soak-fault-job 2.4, upgrade-test-with-real-data 2.3) now write `.github/workflows/` directly and stay open there.

## Guide checks after the implementation

- [ ] one-membership-function-identity-provider 4.3 (#4988). Follow only docs/guides/principals-and-groups.md. Check that sign-in continues without membership when the identity provider tries to add a person to a closed or protected group. Find the group and the rule in the audit entry.
- [ ] break-glass-floor-other-writes 4.1 (#4875). Follow docs/guides/break-glass-accounts.md. Check the refusal and the audit entry when a grant revoke would leave one working account. Check how to replace the last passkey.
- [ ] 130-138-source-filter-sweeps 4.3 (#4966). Follow only docs/guides/runners.md. Pick a sweep pool, find the report bounds and check that each refusal names the command that helps.
- [ ] job-cancel-ends-durable-record 3.2. Follow only docs/guides/job-cancel.md. Cancel a job, read its end state, and check that each refusal names what to do next.
