# ip-allowlists Specification

## Purpose
This capability covers the lists of network addresses that limit console sign-in and CLI access. A site administrator turns the lists on with one switch, and the server denies a request from an address outside an opted-in list. It also sets the limit on the size of a list.

## Requirements

### Requirement: Limit of the list

A write of a list SHALL hold at most 4096 bytes. A write over the limit SHALL answer 400, name the limit and store no change.

#### Scenario: Longest valid list
- **WHEN** a write holds 64 IPv6 entries in the longest form
- **THEN** the server stores the list in both SQL dialects

#### Scenario: List over the limit
- **WHEN** a write holds more than 4096 bytes
- **THEN** the server answers 400, names the limit and stores no change
