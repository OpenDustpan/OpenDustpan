## ADDED Requirements

### Requirement: Refuse a set that cannot be joined

The server SHALL refuse a save of a proxy rule set that cannot be joined with the stored set of another scope of a unit: for a unit, the set of its namespace; for a namespace, the set of each of its units. Two sets cannot be joined when they use one ID, or give one host and port two modes. The server SHALL answer 422 `request.body-invalid` that names the rule and the other scope, change nothing, and write one denied audit entry. The store SHALL run the check in the transaction of the write.

#### Scenario: Unit set uses the ID of a namespace rule
- **WHEN** the namespace holds a proxy rule with the ID `a` and an administrator saves a unit set with a proxy rule with the ID `a`
- **THEN** the server answers 422 that names proxy rule `a`, keeps the unit with no set, and writes one denied audit entry

#### Scenario: Namespace set gives a unit host another mode
- **WHEN** a unit holds a proxy rule of mode `inspect` for `api.example.com:443` and an administrator saves a namespace set with a proxy rule of mode `tunnel` for the same host and port
- **THEN** the server answers 422 that names the proxy rule and the unit, and keeps the namespace with no set

#### Scenario: Stored sets that cannot be joined
- **WHEN** the stored sets of a namespace and a unit cannot be joined
- **THEN** a read of the joined set and of the rendered view fails closed with 500, as the proxy session refuses the sets
