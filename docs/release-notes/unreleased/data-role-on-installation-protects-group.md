### A data role on the installation protects its group

- A group is now protected when its reach holds, on the installation, an action
  on data that `viewer` and `auditor` do not hold. For example, a group with
  `writer` on the installation is protected. A role on one namespace does not
  protect the group for this reason.
- The identity provider can no longer add members to such a group, unless the
  group is trusted from the identity provider. The members that it has stay.
- When the identity provider removes a member of such a group, the server
  suspends the membership and does not end it.
- What to do: read `protected` and `protectedBy` of the groups that your
  identity provider fills. Mark a group as trusted if the identity provider may
  decide who is in it. The page `docs/guides/group-trust-identity-provider.md`
  has the steps.
