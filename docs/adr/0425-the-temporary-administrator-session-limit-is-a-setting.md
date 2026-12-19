# 425. The temporary administrator session limit is a setting

Status: accepted · 2026-12-18. Records a decision of the project owner of 18 October 2026.

Changes:

- Changes ADR 245 decision 10: a record ends at the session limit setting, 1 hour by default, not at 24 hours.

## Context

ADR 245 decision 10 gives one record lifetime for a temporary
administrator: 24 hours after the create, or the maximum of the token
policy when that is shorter.

The project owner decided on 18 October 2026 (item 21.6): "The session
limit is 1 hour, as a setting." The owner repeated the 1 hour default for
the temporary administrator on 13 November 2026. The server already
applies this rule: the installation setting `tempadmin.session-limit`
holds the limit, and its default is 1 hour. The text of decision 10 still
said 24 hours.

This ADR writes the words of the owner into the record. It adds no
decision of its own.

## Decision

1. **The session limit is a setting (owner, 2026-10-18).** The
   installation setting `tempadmin.session-limit` holds the time that a new
   temporary administrator works. Its default is 1 hour. Its range is
   1 millisecond to 24 hours.
2. **A record and its token end at the same time.** They end at the
   shortest of: the session limit, the maximum of the token policy, and
   24 hours, after the create. Nothing extends a record.
3. **A change applies to new records only.** A record that exists keeps
   its end time when an administrator changes the setting.
4. **A longer limit is weaker.** A change to a longer limit needs a fresh
   authentication, as each change that reduces security does.
5. **The audit entry names the limit.** The audit entry of each create
   holds the session limit in force, in seconds.

## Consequences

- ADR 245 gets a pointer to this ADR.
- The guide `docs/guides/host-recovery.md` describes the setting.
