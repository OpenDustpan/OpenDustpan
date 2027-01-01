# Set the runner pool and code location for a workspace

Save the pool and code location once. A planner can then request a manual plan without permission to change either setting. A settings change does not start a job.

## Before you start

Use a test namespace `acme` with these resources:

- A new OpenTofu workspace `jobs-network` with no settings of its own.
- Two [runner pools](runner-pools.md) for jobs, `ci` and `deploy`. Keep runners offline to inspect the job before execution.

Use a POSIX shell and curl 7.82 or later. Set `SERVER` to the server address without a final slash. Set `POOL_ID` to the ID of `ci`, not its name.

Use separate tokens in `MAINTAINER` and `PLANNER` for the namespace roles `maintainer` and `planner`. Keep shell tracing off. Each command prints the response and then the HTTP status.

## Save the settings as the maintainer

List the stacks and workspaces. Expect 200. Set `UNIT_ID` to the `unitID` of `jobs-network`.

```sh
printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units"
```

Read the settings. Expect 200 and `version` 0.

```sh
printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/settings"
```

Stop if the version differs. The PUT replaces the settings. To edit an existing record, preserve the other settings and use the version you read in `If-Match`.

Save the pool ID and the directory `net` in the repository `acme/infra` at ref `main`. This step requires `unit:manage`.

```sh
printf 'Authorization: Bearer %s\n' "$MAINTAINER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  -X PUT -H 'If-Match: "0"' \
  --json '{"pool":"'"$POOL_ID"'","codeLocation":{"repository":"acme/infra","ref":"main","directory":"net"}}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/$UNIT_ID/settings"
```

Expect 200 and version 1. Repeat the settings read. In `effective`, check the values of `pool`, `repository`, `ref` and `directory`. Each must have origin `unit`, which means the workspace itself.

## Request one manual plan as the planner

Omit `pool` and `location` from the job request. The planner has `unit:run-plan`. The request starts only a plan.

```sh
printf 'Authorization: Bearer %s\n' "$PLANNER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  --json '{"unit":{"tool":"opentofu","name":"jobs-network"},"operation":"plan","reason":"review"}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs"
```

Expect 201. Set `JOB_ID` to the response field `id`. Read the job.

```sh
printf 'Authorization: Bearer %s\n' "$PLANNER" | curl -q -sS -H @- -w '\n%{http_code}\n' \
  "$SERVER/api/dustpan/v1/namespaces/acme/jobs/$JOB_ID"
```

Expect 200. With runners offline, expect state `dispatched`. Check that `operation` is `plan` and `poolID` matches `POOL_ID`. Check the repository, ref and directory in `location`. Its `source` must be `unit`. The `defaulted` list contains `pool` and `location`.

## Check the commands of a manual plan

If the workspace selects a [profile for execution](../reference/unit-settings-api.md#execution-settings), check `execution.stepsOrigin` on the job. For plan commands from the profile, `source` is `profile`. Compare `profile` with the stable ID in the workspace settings. The job records the revision number and the digest of the execution block. Check `execution.timeoutsOrigin` separately. The time limit can still come from the tool.

A later edit to the profile does not change the saved steps. If the server cannot find the selected profile, the next start returns 409 with `execution.source-missing`. Check the profile ID in the workspace settings before you retry.

## Overrides for one job

An explicit job value takes precedence over the stored value for that job only. It does not edit the settings of the workspace. A pool override uses the pool name and requires `namespace:manage-runners`. A `location` override requires `unit:define-steps`. With only the planner role, either override returns 403. Omit the override to use the stored value.
