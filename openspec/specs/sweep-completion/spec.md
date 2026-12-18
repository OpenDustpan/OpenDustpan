# sweep-completion Specification

## Purpose
A sweep ends with a completion under a durable claim. This capability covers which lease the store compares when a sweep completes. It does not cover the report of the sweep.

## Requirements

### Requirement: The stored lease holds the claim of a sweep completion

The store SHALL refuse a sweep completion with `durable.ErrClaimLost` when the stored lease of the durable operation has ended, also when the caller presents a copy with a fresh expiry.

#### Scenario: A fresh copy of an ended lease
- **WHEN** A caller completes a sweep with a claim copy that expires in one hour, after the stored lease ended.
- **THEN** The store answers `durable.ErrClaimLost` and the sweep stays running.
