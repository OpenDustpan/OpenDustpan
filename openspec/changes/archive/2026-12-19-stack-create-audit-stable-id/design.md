## Decision

`stack.createRows` sets `p.Entry.ObjectID` to the new stack ID next to `p.Entry.At`. `CreateStackPlaced` of each dialect sets `e.ObjectID = st.ID.String()` on its copy of the entry before the audited transaction, whatever the caller set.

## Contract

No port, endpoint or schema change. The create entry gains `objectId`.
