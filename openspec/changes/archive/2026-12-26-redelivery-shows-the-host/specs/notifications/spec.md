## ADDED Requirements

### Requirement: A person sees the host before and after a redelivery

The delivery history SHALL show the current host of the destination for each delivery that can be sent again. The answer of an accepted redelivery SHALL show the delivery and the same host. The server SHALL show only the host and never another part of the URL. A delivery to an address SHALL show no host.

#### Scenario: The URL changed and the creator approved it
- **WHEN** a delivery stopped, the URL of its webhook destination changed, and the creator resumed the subscription
- **THEN** the history shows the new host for the delivery, and the answer of the redelivery shows the same host

#### Scenario: A delivery that cannot be sent again
- **WHEN** a delivery is pending or has no redeliveries left
- **THEN** the history shows no host for it

#### Scenario: An email destination
- **WHEN** a stopped delivery went to an email destination
- **THEN** the history shows no host and no address for it

#### Scenario: A deleted destination
- **WHEN** the destination of a stopped delivery was deleted
- **THEN** the history shows the delivery with no host
