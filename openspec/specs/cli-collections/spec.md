# cli-collections Specification

## Purpose
The `opendustpan` command makes collections and placement rules, so that a platform engineer needs no raw JSON call before the first run of a tool. This capability covers those commands. It does not cover the collection and placement routes.

## Requirements

### Requirement: CLI commands for collections and placement rules

The `opendustpan` CLI SHALL create and list collections and add, list and delete placement rules through the existing routes, with the admin token of `namespace create`.

#### Scenario: Create a collection
- **WHEN** an engineer runs `opendustpan collection create acme/prod` with an admin token
- **THEN** the CLI calls the collections route of the namespace and prints the stable ID of the new collection

#### Scenario: A rule names an unknown collection
- **WHEN** an engineer runs `opendustpan placement add` with a collection name that the namespace does not have
- **THEN** the CLI makes no rule and prints that the collection does not exist and the command `opendustpan collection list`

#### Scenario: No rule matches
- **WHEN** a new unit matches no placement rule
- **THEN** the 422 answer `placement.no-match` names `opendustpan placement add`

### Requirement: Client command errors name the flag and the fix

A client command SHALL name the flag that is not valid and the valid values or the flag that fixes the error.

#### Scenario: A placement tool that is not valid
- **WHEN** an engineer runs `opendustpan placement add --tool tofu`
- **THEN** the error names `--tool` and the values pulumi and opentofu

#### Scenario: No backup target
- **WHEN** an engineer runs `opendustpan store check --target backup` on a server with no backup target
- **THEN** the error names `--backup-target`
