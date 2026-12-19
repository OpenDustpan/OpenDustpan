# pulumi-stack-tags Specification

## Purpose
The tags of a Pulumi stack that the Pulumi CLI sets through the Pulumi Cloud-compatible API. This capability covers the checks of a tag name, a tag value and the number of tags, and the audit record of a tag change. It does not cover the tag filter of the stack list.

## Requirements

### Requirement: The server sets no limit on the number of stack tags

The Pulumi Cloud-compatible API SHALL accept a stack tag map of any number of tags that fits into the request body, because the Pulumi CLI sets no limit on the number of tags. It SHALL refuse a tag name that is not 1 to 40 characters of letters, digits, `-`, `_`, `.` and `:`, and a value that is not valid UTF-8 text of at most 256 bytes, with 400 and the code `stack.invalid-tags`.

#### Scenario: A stack takes more than 64 tags

- **WHEN** a client sets 100 tags on a stack
- **THEN** the server stores the 100 tags and answers 200

#### Scenario: A bad tag name is refused

- **WHEN** a client sets a tag with a name of 41 characters
- **THEN** the server answers 400 with the code `stack.invalid-tags` and stores no tag

### Requirement: The audit record of a tag replace names each changed key

When a tag replace changes more keys than one audit entry holds, the store SHALL append one audit entry for each batch of at most 256 changes, in the transaction of the replace. Together the entries SHALL name each key that the replace adds, removes or changes, and no entry SHALL hold a tag value.

#### Scenario: A replace of many keys

- **WHEN** a stack has 100 tags and a replace sets 256 other tags
- **THEN** the store keeps the 256 tags and appends two audit entries that together name the 356 changed keys
