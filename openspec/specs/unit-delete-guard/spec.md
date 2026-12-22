# unit-delete-guard Specification

## Purpose
The delete guard keeps a person from dropping the record of live resources by mistake. It covers the forced delete of a stack through the Pulumi Cloud-compatible API: the separate action `unit:delete-forced`, the refusal, and the audit entries. It does not cover the delete of an OpenTofu workspace, which needs `unit:manage` only, or the refusal of a delete without force.

## Requirements

### Requirement: A forced delete of a stack with resources needs unit:delete-forced

The server SHALL refuse `pulumi stack rm --force` of a stack whose latest checkpoint manages resources, or cannot be read, unless the caller holds `unit:delete-forced` on the stack. A refusal SHALL answer `403`, delete nothing, and write a denied audit entry with the action `unit:delete-forced`. An accepted delete SHALL write its audit entry with the action `unit:delete-forced`.

#### Scenario: a maintainer
- **WHEN** a maintainer runs `pulumi stack rm --force` on a stack with one managed resource
- **THEN** the CLI fails with a message that names `unit:delete-forced`, the stack stays, and the log holds a denied entry for `unit:delete-forced`

#### Scenario: an admin
- **WHEN** an admin runs the same command
- **THEN** the stack is deleted and its audit entry has the action `unit:delete-forced`

#### Scenario: a stack with no resources
- **WHEN** a caller with `unit:manage` only runs `pulumi stack rm --force` on a stack with no managed resource
- **THEN** the stack is deleted

### Requirement: The stack service refuses a forced delete without the override

`stack.Service.ForceDelete` SHALL return `ErrDeleteOverride` and change nothing for a stack with resources when the audit entry does not name exactly `unit:delete-forced`, and SHALL fail when it cannot count the resources.

#### Scenario: a caller that skipped the check
- **WHEN** a caller calls `ForceDelete` for a stack with resources with the entry action `unit:manage`
- **THEN** the answer is `ErrDeleteOverride` and the store gets no delete
