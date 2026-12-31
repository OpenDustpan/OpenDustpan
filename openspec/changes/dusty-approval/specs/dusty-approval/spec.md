## ADDED Requirements

### Requirement: One conversation per Dusty session

The server SHALL bind a new stable session ID to one person, one conversation
and its source credential. It SHALL record start, last activity, end and cause.

#### Scenario: Start

- **WHEN** a person starts two conversations from a live console session or personal access token
- **THEN** each gets a distinct Dusty session and one start entry
- **AND** a delegated token, machine, agent or break-glass session gets a denial and no session

#### Scenario: End

- **WHEN** the person or administrator ends the session, its source ends, expires or is revoked, the person or Dusty is disabled or deleted, SCIM removes the person, the identity provider terminates access, or either timer expires
- **THEN** the first end wins, with one end entry and cause, even on retry
- **AND** at 30 minutes idle or 8 hours from start by default, the next call sees an ended session even before a sweep
- **AND** a run stops with `session-ended` and the cause, subject only to the confirmed phase rule. A new conversation cannot renew the old session

### Requirement: The person decides on server evidence

The server SHALL bind each pending request to its session, time and state.
Each step SHALL retain its exact action, stable target, full arguments or plan
and corresponding digest, server summary and separate Dusty text.

#### Scenario: Request

- **WHEN** Dusty proposes 1 through 10 steps within the pending request limit (default 10 per session)
- **THEN** the person sees each step, effect, digest, valid scopes and expiry and can answer each step or the batch
- **AND** an empty or oversized batch or an eleventh pending request at the default limit creates nothing and records one denial

#### Scenario: Answer

- **WHEN** the same person answers in a live console session without an agent
- **THEN** deny grants nothing and allow binds only the selected steps to their displayed scope
- **AND** Dusty can propose and read state only. A token answer, other person, changed plan, stale session or replay cannot change the decision and gets one denial
- **AND** when one selected step changed, the server refuses the whole selection, names the changed step and offers the new selection in one step

### Requirement: Limit each approval

The server SHALL offer once by default for each eligible step. Administrators
can disable session, hours and always separately per family. All three SHALL
default to off for `operate`. A deny cannot be overridden by a wider scope.

#### Scenario: Once

- **WHEN** two calls race for one approval in the same session with the same action, object and digest
- **THEN** at most one consumes it and proceeds. A different digest, another session, session end or age of 15 minutes prevents use
- **AND** a destroy or stateful replacement accepts only once, with typed confirmation on by default. Job confirmation remains separate and bound to the plan

#### Scenario: Session

- **WHEN** arguments change for the same action and object in the same live session
- **THEN** a session approval still matches. Another object matches only after explicit widening to that type in that namespace
- **AND** another session never matches, even for the same person

#### Scenario: HoursGrant

- **WHEN** the person selects two permitted hours at 10:00 UTC
- **THEN** one grant entry names scope `hours`, N = 2, expiry 12:00 UTC that day and a new approval ID. Sign-out at 10:10 leaves it usable in a new session until 12:00 exclusive
- **AND** no use extends it. A new grant gets a new ID
- **AND** 1 and 24 are valid within the cap. A fraction, zero, negative, 25, a value above the cap or a disabled scope gets one denial with code and submitted numeric N, no clamp and no grant

#### Scenario: HoursMatch

- **WHEN** a later step uses the same holder, Dusty principal, namespace, action, object kind and object ID with the original grant still live
- **THEN** a rename or new arguments leave the match intact
- **AND** changing any one key, deleting and recreating the target, expiry or an earlier end gives no match. Ask again or deny with `approval-unavailable` if nobody can answer
- **AND** the server checks the person again at the moment of the ask. A disabled person never gets one

#### Scenario: HoursUnavailable

- **WHEN** the transactional use check times out, fails to read the approval or its end state, or finds an unknown action, kind or state
- **THEN** deny with `approval-unavailable` and one denial entry even with a person present. Do not prompt, dispatch or record use

#### Scenario: Always

- **WHEN** the person chooses always
- **THEN** create a listed personal allow rule for that exact action and stable object ID with its own stable ID and expiry of 1, 7 (default) or 30 days or no expiry, subject to the administrator cap
- **AND** deleting it ends its effect. A disabled scope or forbidden expiry creates no rule
- **AND** while `freshAuthEnabled` is on, a new allow rule or a policy change that widens access needs a fresh step of the person. Without it, the server refuses the change and records one denial

#### Scenario: AlwaysCap

- **WHEN** always is enabled and no administrator has set a finite cap
- **THEN** the person can select no expiry without separate permission. The default is seven days. An hours approval always expires
- **AND** if an administrator sets a one-day cap before the answer, reject no expiry, seven days and 30 days with a denial and no rule. Require an explicit one-day choice
- **AND** if the server cannot read the cap, it grants no rule

#### Scenario: Cut

- **WHEN** the person or administrator revokes an hours or always approval, the person or Dusty is disabled, or the backing namespace grant ends
- **THEN** the approval ends immediately, even for a rule with no expiry, with one entry naming ID, cause, actor and time. Restoring access cannot reactivate it
- **AND** ending a session, rule or approval requires no fresh step under either authentication setting

### Requirement: Recheck authority at each step

The server SHALL require current person access, Dusty's ceiling and a valid
basis for each step. An approval SHALL confer no additional access.

#### Scenario: Policy

- **WHEN** a rule allows a step but its action is unclassified or never, authority is missing, a namespace is blocked or a stricter ceiling forbids it
- **THEN** deny before protected access. Apply the strictest installation, federation and namespace settings on the next call and show all effective values through the API
- **AND** otherwise evaluate deny, ask, allow, autonomy and finally ask, regardless of specificity. An unreadable policy or rule or unknown rule family requires an answer and cannot authorize a call

#### Scenario: Autonomy

- **WHEN** an `allowed` read within the ceiling has no matching rule
- **THEN** `ask` prompts and `reads` (default) and `rules` record the autonomy setting ID and run it without a prompt
- **AND** at `rules` a permitted matching allow rule can authorize a proposal. A session or permanent deny still wins and has no administrator duration cap

#### Scenario: Phase

- **WHEN** a session or required approval ends during a job
- **THEN** by default `finish-confirmed` permits only the already confirmed phase to finish. With `stop-now` even that phase stops at its next call
- **AND** no new phase starts. The end transaction disables dependent standing objects, cancels dependent queued work and records the end. Timed ends use a fenced sweep

#### Scenario: Unattended

- **WHEN** scheduled work would ask
- **THEN** deny immediately with `approval-unavailable`. Each denied call writes one denial. A denial from a standing object disables it at once with a separate actor and cause entry linked to that denial and visible in why

### Requirement: Identify the decision

Each step SHALL carry the seven ordered `agent/1` fields `agentRun`,
`agentSession`, `tool`, `argsDigest`, `breakGlass`, `secretStage` and
`approvalID`. The session ID identifies the conversation. Field seven
identifies the allowing approval, session approval, rule or autonomy setting
and is empty without one, subject to the unknown ID denial below.

#### Scenario: Evidence

- **WHEN** an authorized person inspects an hours use
- **THEN** exactly one separate use entry names approval ID, action and object ID in addition to the action entry with that ID. Why names both grants, approval, creator, holder, scope, grant time and expiry
- **AND** grant, expiry and revoke each accept an approval-only block without a run. Record one entry per request, answer, approval use, expiry and policy change. A grant that records an answer counts once. Record one entry per rule creation, use, expiry and deletion. Support filters by session and rule

#### Scenario: BadID

- **WHEN** a step supplies a well-formed unknown approval ID
- **THEN** deny once and retain the ID with "unknown approval"
- **AND** for a malformed ID deny once with "malformed approval ID" and retain no part of the value. Neither case produces a success entry or dispatch
