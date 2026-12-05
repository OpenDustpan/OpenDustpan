## ADDED Requirements

### Requirement: ordered-apply-start

For a change order that discovery made, the operation `changeorder.apply` SHALL start the apply of a unit only after the apply of each unit that it depends on succeeded. A unit whose plan has no change SHALL count as succeeded for its dependents.

#### Scenario: A chain applies in order
- **WHEN** the revision holds the chain `a`, `b`, `c` (`c` depends on `b`, `b` depends on `a`) and a person asks for the apply
- **THEN** the apply job of `a` starts first, the apply job of `b` starts after the apply job of `a` succeeded, and the apply job of `c` starts after the apply job of `b` succeeded.

#### Scenario: A waiting apply names its dependencies
- **WHEN** the apply job of `a` runs
- **THEN** the change order shows the apply of `b` as `waiting`, with the stable unit ID of `a` in `waitingFor`.

#### Scenario: A dependency with no change
- **WHEN** the plan of `a` has no change and `b` depends on `a`
- **THEN** the apply job of `b` starts at the apply request.

#### Scenario: A repeated sync starts no second apply
- **WHEN** `ObserveJob` runs two times for the same succeeded apply job of `a`
- **THEN** the apply job of `b` starts one time.

### Requirement: no-order-without-discovery

For a change order that discovery did not make, the operation `changeorder.apply` SHALL start the apply jobs with no order between them.

#### Scenario: A change order with no discovery job
- **WHEN** a person asks for the apply of a change order with 3 units and no discovery job
- **THEN** the core starts the 3 apply jobs at the apply request.
