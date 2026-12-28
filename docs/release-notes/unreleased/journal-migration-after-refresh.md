### A state migration after a refresh no longer blocks a stack

- A journaled `pulumi up --refresh --run-program` can now migrate the state of
  a component after the refresh removed a resource that another resource still
  depends on. It can also migrate a state in which a resource refers to another
  one by an alias. Before, the server could not build the state of such an
  update. The update did not end, and `pulumi cancel` and `pulumi stack export`
  answered 500.
- What to do: after you update the server, run `pulumi cancel` for a stack that
  this blocked. The server kept the journal of the update and can now build its
  state.
