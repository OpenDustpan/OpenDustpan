Issue: #4123. Part of the milestone 5 exit test, step 13 (output sharing in both directions).

## Why

**Persona: developer** with a Pulumi stack `app` and an OpenTofu workspace
`network` in one namespace. The stack needs the VPC ID of the workspace, and the
workspace needs a value of the stack. A Pulumi program can read an OpenTofu state
through a package. OpenTofu has no built-in way to read a Pulumi stack. A profile
can bridge the tools in both directions, but an open refuses each provider block
today.

The user path after this change:

1. **API.** Save a sharing rule on the producer that names the consumer unit
   (the route exists).
2. **API.** `POST /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/revisions`
   saves a profile with this block:

   ```yaml
   providers:
     network:
       use: outputs/opendustpan
       with:
         units:
           core:
             unit: "opentofu:acme/network"
             outputs: [vpc_id]
   exports:
     opentofu:
       vpc_id: ${ providers.network.core.vpc_id }
   ```

3. **API.** Attach the profile to the consumer unit, and start a job.
4. The tool gets the value.
5. **Docs page.** `docs/guides/output-sharing.md` walks this path for both
   directions.

| Error the person may hit | What the answer says | What helps |
| --- | --- | --- |
| The save names a unit that does not exist, or that the author cannot read | The unit reference and the block. The two cases give one answer. | `GET /api/dustpan/v1/namespaces/{namespace}/units` |
| The author or the authority lacks an action | The action and the source unit | A grant of a role with `unit:read-outputs` |
| No sharing rule names the unit of the job | The source unit and the unit of the job | A sharing rule on the source unit |
| The source does not have the output, does not share it, or has it as a secret that no rule names | One message with the three causes, so that a job cannot probe for names | `GET .../units/{unit_id}/sharing-rules` on the source unit |
| A shared output is secret | The output, and that the provider does not support a secret output yet | A plain output, or a secret of the profile itself |
| The source unit is gone or has no state | The source unit | An apply of the source unit |
| The client encrypted the state | The source unit and the reason | The guide: the server cannot read this state |

## Evidence (main at 92e59b03)

- `rg -n 'outputs/opendustpan' --glob '*.go'` finds comments of `pkg/outputshare`
  only. No adapter exists.
- (read only) `pkg/profile/open_resolve.go`, `resolveDoc`: "which the open cannot
  run yet" for a document with a provider block.
- (read only) `pkg/outputshare/ports.go` defines `ReadByAttachment` and the port
  `Attachments`. (read only) `internal/outputsharesvc/jobread.go` answers
  `Secrets: false` for each job and `CheckSecrets` for each request of a secret.
- `go doc ./pkg/outputshare Rule`: the fields are `CreatedAt`, `ID`, `CreatedBy`,
  `Producer` and `Consumer`. A rule cannot name an output.
- `outputshare.Outputs` answers no value for a secret output.

## What changes

- NEW provider adapter `outputs/opendustpan`, for a source unit of the namespace of
  the profile, of any tool.
- A save resolves each `unit` to its stable ID, checks the author, and stores the
  ID with the revision.
- The service of output sharing decides a read by an attachment, with the attachment
  authority, at the job start and at each open.
- An attach and a re-authorize check the source units for the caller.
- An open runs a block `outputs/opendustpan`. Each other provider block still fails
  with `profile.ErrProvider`.
- Docs: both directions in `docs/guides/output-sharing.md`, and the block in
  `docs/reference/profiles-api.md`.

Not in this change:

- **A secret output.** The open refuses it with an error that says so. ADR 393 decision 6
  (owner) encrypts a shared secret to the key of the reader, and the owner first confirms
  if this applies inside one namespace (lead, 2026-12-22).
- A source unit of another namespace. ADR 393 gives that read to a linked unit.
- `outputs/opentofu-state` and `outputs/external`.
- The read of an OpenTofu state by a Pulumi program through its package. The e2e
  step for it stays.
- The console page.

This change needs these changes first: `open-profiles-in-runner-jobs` (the pins, the
attachments and the delivery), and `name-outputs-in-sharing-rules` (the outputs that a
rule shares).

## ADR check

- **ADR 207 decision 7** (owner-tagged in part; ADR 273 supersedes the action):
  "`outputs/opendustpan` is the bridge between the tools (owner)." "A save resolves
  each `unit` reference to the ID of the unit and stores the ID with the revision."
  "**A job open needs both rules.**" The change does each. It refuses a secret
  output, which ADR 207 allows, until the question on ADR 393 decision 6 has an answer.
- **ADR 273 decision 5** (changed by ADR 393): "check 2 uses `unit:read-outputs` in
  place of `unit:read`." So this change checks `unit:read-outputs`. "the profile service passes only
  a reference (`ReadRequest.Attachment`)" and "The `Checker` does not trust the reference." The change
  keeps both. **One point departs from the text:** ADR 273 reads the attachment "for the job of the
  job-ID claim of the job token". The server opens the profile before it makes that token, so the
  `Checker` reads the live job from the claim of the job session. Open question 2 asks for the decision.
- **ADR 393** (owner): decision 5, "The producer can limit a rule to chosen fields." Decision 1, a rule stores stable IDs. Decision 3, "Check 2 of ADR 273 decision
  5 stays for reads inside one namespace only." Decision 7, a linked unit carries a
  read across a boundary. The change follows each. No secret value leaves the
  producer, so decision 6 does not apply.
- **ADR 391** and **ADR 362** (owner): a stored reference is a stable ID. The change
  stores the unit ID.
- **ADR 361** (changed by ADR 409): it covers scopes of every object. This change reads
  one named unit and lists nothing. Not applicable.
- **ADR 413 decision 2** (owner; extended by ADR 418): "The flag sits on read entries: a
  static entry or a login block." An outputs block is neither, so it has no flag, and a
  run of an untrusted ref gets no value of it.
- **ADR 409 decision 1** (owner; it amends ADR 405 decision 1): "With
  `reviewRequestPlans.profiles` set to `none`, a plan of a ref that is not protected opens no
  profile." "The value `read`, the error and the change rules of the setting in ADR 405 decision 1
  stay." The setting does not exist on main. `open-profiles-in-runner-jobs` refuses the start of such
  a job. Under a later value `read`, this provider still refuses, because an outputs block has no flag
  (lead, 2026-12-22: the plan "fails with an error that names the block, never with an empty value").
- **ADR 203 decision 4** (not owner-tagged; no later ADR changes it): "The server checks the authority
  again at each open of a job". Its table names `unit:read` on the source unit, which ADR 273 replaced
  with `unit:read-outputs`.
- **ADR 203 decision 5** (changed by ADR 222, 225 and 300 for the open rule only): "An attach and a
  re-authorize also need each check of the table of decision 4 for the caller." The change adds this
  check for the source units.
- **ADR 200 decision 4** sketches a port `UnitOutputs` in `pkg/profile`. ADR 273 later
  put the checks in `pkg/outputshare`. This change makes no second port for the read.
- **ADR 250**: the layers are in `design.md`.

## Open questions

1. **The shape of the provider port.** The outputs of this block depend on its inputs, and
   the port has a fixed list. The checker needs the job and the reference of the block, and
   the port has only a free map of claims. `BlockError` must also pass three more error
   classes. `design.md` proposes a change. Decides: the
   owner of the port, `add-profile-provider-port-its`.
2. **The source of the job ID.** ADR 273 decision 5 names the claim of the job token, and no such
   token exists at the open. Proposal: the `Checker` reads the live job from the claim of the job
   session, which the credentials route authenticated. RFC 148 (#5658) has the question and the options. Decides: the project owner.

Considered and answered:

- An output that holds a secret deep inside an object: the open refuses it as a secret
  output. A partial value with a marker in it would reach the tool as if it were the value.
- A secret output: a refusal that names the output, and never an empty value.
- A new state between two phases of one job: each open reads the latest state. The audit
  entry names the state. ADR 393 decision 8 pins a linked unit only.
- A rollback copies the stored unit IDs. It never binds the profile to a new unit that has the old name.
- A block that names the unit of the job itself: no sharing rule, as on main, and the authority still
  needs the action.
- A rollback skips a source that is gone, and checks the author on each other one.
- A direct open by a person: the grants of the caller decide, and no sharing rule applies
  (ADR 273 decision 2).
