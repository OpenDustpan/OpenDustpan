# Schedule triggers

**A saved schedule does not start a job in this version.** The server stores
the rule and the next matching time for an enabled trigger. No scheduler
tick checks for due triggers.

The daily example in [Run triggers](run-triggers.md#save-a-trigger)
names no principal to run the plan. The dispatcher currently refuses
automatic starts for schedules. If it receives a valid slot for this
enabled trigger, it records one denial per attempt with the reason
`trigger.run-as-denied`.
The passage of time alone produces no such entry.
[Firing a trigger by hand](run-triggers.md#fire-a-trigger)
tests a separate path.

## Check the time of a saved schedule

1. Follow [Run triggers](run-triggers.md#before-you-start) to save
   a daily schedule. Keep the `id` from the HTTP 201 response.
2. Send `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}`
   with that ID as `{trigger_id}`.
3. Check `enabled` and read `frequency.expression`. For example, `22 1 * * *`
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

## Disable or re-enable a schedule

Send `PUT` to the same path as the `GET`. It replaces the rule. Keep the
current frequency unless you want to change it. For the daily schedule,
use `"frequency":{"preset":"daily"}`. For the weekday schedule,
send this body to disable the trigger.

```json
{"kind":"schedule","frequency":{"cron":"30 4 * * 1-5"},"enabled":false}
```

If the trigger names a `runAsPrincipal`, send that ID again in each `PUT`.

The server keeps the rule and clears the next time. To re-enable it,
send the same body with `"enabled":true`. If you omit `enabled`, it
defaults to `true`. After each HTTP 200 response, repeat the `GET`.
Check `enabled` and `frequency.expression`.

When you re-enable a schedule, the server finds the next time after
the current database time. It skips the disabled interval. A change of
frequency also sets a new time. Saving the same frequency while the
trigger stays enabled preserves the stored time.

## If the namespace has no jobs pool

A save requires a runner pool with purpose `jobs` in the same namespace.
This includes a `PUT` to re-enable a trigger. Without the pool, the server
returns HTTP 409 with `runner.pool-required` and saves no change.
Check `errorArgs` for `purpose` set to `jobs` and `feature` set to
`schedule-triggers`. [Make a pool](runner-pools.md#make-a-pool)
and repeat the save.
