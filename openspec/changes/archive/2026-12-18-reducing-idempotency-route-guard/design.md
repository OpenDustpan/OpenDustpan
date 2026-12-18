## Design

The middleware that the route picks also checks the route. The list in pkg/maintenance stays the only list. The check is a defense-in-depth layer: the route table and the stores do not rely on it.
