## ADDED Requirements

### Requirement: Check and comment

When the plans of a review request start, the server SHALL publish one summary check in the state pending. When the plans finish, the server SHALL publish the end state of the summary check, one check for each unit and one edited plan comment.

#### Scenario: Three units
- **WHEN** a push touches three units and their plans finish
- **THEN** the review request has one summary check, three unit checks and one comment

#### Scenario: Plans start
- **WHEN** the first plan of a head commit starts
- **THEN** the review request has the summary check `opendustpan/plans` in the state pending

#### Scenario: Second push
- **WHEN** a second push finishes its plans
- **THEN** the same comment shows the new results and no second comment exists

### Requirement: Summary check state

The server SHALL report the summary check `opendustpan/plans` as passed only when every unit plan succeeded or found no changes. While a unit plan has not finished, the server SHALL report it as pending, also when another unit plan failed. If every unit plan is at its end and one failed or is missing, then the server SHALL report it as failed.

#### Scenario: Approval wait
- **WHEN** every plan succeeded and one unit waits for an approval
- **THEN** the summary check passes, the row of that unit says that it waits for an approval, and the apply stays blocked

#### Scenario: Failed plan
- **WHEN** every unit plan is at its end and one failed
- **THEN** the summary check fails and names that unit

#### Scenario: Missing plan
- **WHEN** a unit that the push touches has no plan because its start was refused
- **THEN** the summary check fails and names that unit

#### Scenario: Plan still runs
- **WHEN** one unit plan has not finished and another one failed
- **THEN** the summary check is pending

#### Scenario: No change
- **WHEN** a plan has no change
- **THEN** that unit counts as passed

#### Scenario: Zero units
- **WHEN** the match of all the changes of the review request ends with no error and with no unit
- **THEN** the summary check passes with the text "No stacks or workspaces affected"

#### Scenario: Match fails
- **WHEN** the server cannot match the review request to units, for example because the Git host does not answer
- **THEN** the summary check stays pending, a retry runs later, and the text says why the check waits and names the command that tries again

#### Scenario: Try again after a failed match
- **WHEN** a person who can start plans in the namespace runs the command of the text, or a new push arrives
- **THEN** the server matches the review request again, and the check shows the new result

#### Scenario: Try again with no permission
- **WHEN** a person who cannot start plans in the namespace runs the command
- **THEN** the server answers 403, writes a denied audit entry and starts no match

#### Scenario: Later push touches no unit
- **WHEN** the first push breaks the plan of a unit, and a second push changes only a file that no unit watches
- **THEN** the server plans that unit again for the new head, and the summary check does not pass with the text "No stacks or workspaces affected"

#### Scenario: Refused push
- **WHEN** the server refuses a push, for example a push from a fork
- **THEN** the summary check does not pass

### Requirement: Preview approval of an untrusted ref

While a unit plan of an untrusted ref waits for a preview approval of the head commit, the server SHALL report the summary check as pending. The text of the check SHALL say that it waits for a preview approval and who can approve.

#### Scenario: Approval is missing
- **WHEN** a review request of an untrusted ref affects a unit whose plan needs a preview approval, and the head commit has none
- **THEN** the summary check is pending, and its text names the preview approval and who can approve

#### Scenario: New head
- **WHEN** a new push arrives after the approval of an older head commit, and a plan of the new head needs a preview approval
- **THEN** the summary check of the new head is pending until that head has an approval

#### Scenario: No approval is needed
- **WHEN** no plan of the untrusted ref needs a preview approval
- **THEN** the summary check does not wait for one

### Requirement: Head binding

If the head commit of the review request differs from the commit of the plans, then the server SHALL write no check and no comment.

#### Scenario: Stale event
- **WHEN** a late event names an older head commit
- **THEN** no check or comment changes

### Requirement: Host error

If the Git host does not answer, then the server SHALL fail the write with the answer of the Git host.

#### Scenario: Host down
- **WHEN** the Git host returns an error on a check write
- **THEN** the write fails with that answer, the summary check is not reported as passed and a retry runs later

### Requirement: Comment table

The server SHALL write one table row for each unit with its status, its counts, its resource addresses with their kind of change and a link to the change order.

#### Scenario: Row content
- **WHEN** the renderer builds the comment
- **THEN** each row holds the status, the counts, the addresses with their kind of change and the link, and no value

#### Scenario: Secret value
- **WHEN** a plan holds a secret value
- **THEN** the comment shows no value

#### Scenario: Long list
- **WHEN** the comment text exceeds 60,000 characters
- **THEN** the comment cuts the address list so that the whole comment holds at most 60,000 characters and links to the change order

### Requirement: Comment repair

If the comment of a review request was deleted, then the server SHALL post one new comment.

#### Scenario: Deleted comment
- **WHEN** an edit finds the comment deleted
- **THEN** the server posts one new comment and keeps one comment

#### Scenario: Foreign marker
- **WHEN** a comment by another author holds the marker
- **THEN** the server does not edit it and posts its own comment

#### Scenario: Duplicate marker
- **WHEN** two own comments hold the marker
- **THEN** the server keeps the oldest and deletes the other

### Requirement: Edit order

While an edit of the comment runs, the server SHALL refuse a write with an older version number.

#### Scenario: Slow holder
- **WHEN** a slow edit resumes after a newer edit finished
- **THEN** the older write is refused and the newer comment stays

#### Scenario: Crash after post
- **WHEN** the server stops between the post and the record of the comment ID
- **THEN** the next edit finds the comment by its marker and posts no second comment
