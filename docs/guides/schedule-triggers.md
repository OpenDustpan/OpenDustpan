# Schedule triggers

**A saved schedule does not start a job in this version.** The server stores
the rule and the next matching time for an enabled trigger. No scheduler
tick checks for due triggers.

The daily example in [Run triggers](run-triggers.md#save-a-trigger)
names no principal to run the plan. The dispatcher currently refuses
automatic starts for schedules. If it receives a valid slot for this
enabled trigger, it records one denial per attempt with the reason
`trigger.run-as-denied`.
The passage of time alone produces no such entry. For this denial, use
the `GET` below to inspect the rule. A new save cannot enable automatic starts.
[Firing a trigger by hand](run-triggers.md#fire-a-trigger)
tests a separate path.

## Check the time of a saved schedule

Use curl 7.76 or later. Set `api` and `unit_id` and prepare the private
`access.header` file as in [Before you start](run-triggers.md#before-you-start).
Use the personal token of a namespace administrator. Stop before the save
in that guide. The commands here keep the error body when a save fails.

To create one daily schedule, run this command once.

```sh
curl -q -sS --fail-with-body -H @access.header -d '{"kind":"schedule","frequency":{"preset":"daily"}}' "$api/units/$unit_id/triggers"
```

For HTTP 409, see [If the namespace has no jobs pool](#if-the-namespace-has-no-jobs-pool).
After HTTP 201, set `trigger_id` to the `id` in the response. If you already
have a schedule, use its ID and start with this `GET`.

```sh
curl -q -fsS -H @access.header "$api/units/$unit_id/triggers/$trigger_id"
```

Check `enabled` and read `frequency.expression`. For example, `22 1 * * *`
means 01:22 UTC each day. Your time can differ.

The server spreads preset times across the period. The stable ID of the
stack or workspace determines the offset. The same ID and preset give the
same expression. Different IDs can share a time.

| Preset | What the ID determines in UTC |
| --- | --- |
| `hourly` | The minute of each hour |
| `every-6-hours` | The minute and the first hour (0 through 5), then every six hours |
| `daily` | The hour and minute |
| `weekly` | The day of the week, hour and minute |

## Choose a fixed time

Set exactly one of `frequency.preset` and `frequency.cron`. The server
copies a custom `cron` into `expression` without an offset. Send only the
preset or cron value in `frequency`. The response adds `expression`.

Use five fields in UTC, separated by single spaces. In order, they give
the minute, hour, day of the month, month and day of the week.
For example, `30 4 * * 1-5` means 04:30 UTC Monday through Friday.

For HTTP 400 with `trigger.invalid`, check the preset or the expression.
A custom expression must match at least one time. Consecutive times must
be at least one hour apart. The server refuses both `0 0 30 2 *`
(February 30) and `*/30 * * * *` (every 30 minutes).
For a refused creation, use the daily `POST` above to save a valid preset.
For a refused replacement, fix the frequency in the same `PUT`.

## Disable or re-enable a schedule

A `PUT` replaces the rule. This example changes the daily schedule to
weekdays at 04:30 UTC and disables it. To keep the daily schedule, use
`"frequency":{"preset":"daily"}` instead. If the trigger names a
`runAsPrincipal`, send that ID again in each `PUT`.

```sh
curl -q -sS --fail-with-body -H @access.header -X PUT -d '{"kind":"schedule","frequency":{"cron":"30 4 * * 1-5"},"enabled":false}' "$api/units/$unit_id/triggers/$trigger_id"
```

The server keeps the rule and clears the next time. To re-enable it,
send the same body with `"enabled":true`. If you omit `enabled`, it
defaults to `true`. After each HTTP 200 response, repeat the `GET`.
Check `enabled` and `frequency.expression`.

When you re-enable a schedule, the server finds the next time after
the current database time. It skips the disabled interval. A change of
frequency also sets a new time. Saving the same frequency while the
trigger stays enabled preserves the stored time.

## If the namespace has no jobs pool

A save of a trigger that is on requires a runner pool with purpose `jobs` in
the same namespace. This includes a `PUT` to re-enable a trigger. A `PUT` with
`"enabled": false` needs no pool, so you can always turn a trigger off. Without the pool, the server
returns HTTP 409 with `runner.pool-required` and saves no change.
Check `errorArgs` for `purpose` set to `jobs` and `feature` set to
`schedule-triggers`.

On a server with a public URL, run this command as a namespace
administrator. Choose an unused pool name. Keep the purpose `jobs`.

```sh
curl -q -sS --fail-with-body -H @access.header -d '{"name":"jobs","purpose":"jobs"}' "$api/runner-pools"
```

After HTTP 201, repeat the refused save.
