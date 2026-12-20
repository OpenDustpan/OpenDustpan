# notification-filter Specification

## Purpose
The filter of a notification subscription selects which notifications of a namespace go to its destination: by type, by unit or collection, by tool and by a minimum severity. This capability covers the stored form of the object part of the filter, its API shape and its match. It does not cover the routes of destinations or the delivery of a notification.

## Requirements

### Requirement: A notification filter names units and collections by stable ID

The filter of a subscription SHALL store each unit entry and each collection entry as the stable ID of the unit or the collection, with the reference as a label only. The filter SHALL select each unit of a tool through a tools list. The filter SHALL store no name pattern and no name prefix, and no name SHALL decide a match.

#### Scenario: A rename keeps the subscription
- **WHEN** a person renames a unit that a filter names
- **THEN** the filter still selects the notifications of the unit and the read shows the new reference

#### Scenario: A unit made again with the name does not match
- **WHEN** a person deletes a unit that a filter names and makes a unit with the same name
- **THEN** the filter does not select the notifications of the new unit and the read marks the entry missing

#### Scenario: A pattern is refused
- **WHEN** a request sends a filter entry that is a text, such as `opentofu:shop/*`
- **THEN** the server answers 400 `sink.subscription-invalid` with a text that names `filter.tools`, and stores nothing

#### Scenario: An ID of another namespace is refused
- **WHEN** a request sends the ID of a unit of another namespace
- **THEN** the server answers 404 `sink.subscription-object-not-found`, the answer names no other namespace, and the server writes a denial entry

#### Scenario: A collection selects its units at route time
- **WHEN** a notification of a unit in a collection that a filter names is routed
- **THEN** the filter selects it

#### Scenario: A tool selects each unit of the tool
- **WHEN** a filter lists the tool `opentofu` and a notification of a live OpenTofu workspace of the namespace is routed
- **THEN** the filter selects it

#### Scenario: A stored entry with a name is corrupt
- **WHEN** the store reads a subscription row whose entry has no ID, a name, or an unknown kind or tool
- **THEN** the codec returns ErrCorrupt
