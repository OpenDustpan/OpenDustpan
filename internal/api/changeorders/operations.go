package changeorders

import (
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

// tagChangeOrders is the tag of every operation of this adapter.
const tagChangeOrders = "change-orders"

// operationLabels names the routes of this adapter. The key is the pattern of
// the route. Each call builds the table again.
func operationLabels() map[string]apidesc.Label {
	orderDocument := orderDocument()

	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPost, ordersPath): apidesc.Name("createChangeOrder", tagChangeOrders).
			WithStatus(http.StatusCreated).WithETag().On(apidesc.KindUnit).
			WithBodies(apidesc.Typed[createBody]("CreateChangeOrderRequest"), orderDocument),
		apidesc.Pattern(http.MethodGet, ordersPath): apidesc.Name("listChangeOrders", tagChangeOrders).
			On(apidesc.KindUnit).WithQuery(
			apidesc.StringParam("state", "Keeps the change orders in this state. One of the states must match.").
				Repeat(),
			apidesc.StringParam("unit", "Keeps the change orders that hold the unit with this unit ID."),
			apidesc.StringParam("author", "Keeps the change orders with an author of this principal ID."),
			apidesc.IntegerParam("pageSize", "The largest number of change orders on the page, 1 to 100."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same namespace."),
		).
			WithBodies(apidesc.NoBody, listDocument()),
		apidesc.Pattern(http.MethodGet, orderPath): apidesc.Name("getChangeOrder", tagChangeOrders).
			WithETag().On(apidesc.KindUnit).WithBodies(apidesc.NoBody, orderDocument),
		apidesc.Pattern(http.MethodPost, closePath): apidesc.Name("closeChangeOrder", tagChangeOrders).
			WithETag().On(apidesc.KindUnit).
			WithBodies(apidesc.Typed[closeBody]("CloseChangeOrderRequest"), orderDocument),
	}
}

// orderDocument is the body of a change order.
func orderDocument() apidesc.Body {
	return apidesc.Typed[orderResponse]("ChangeOrder", orderDeclarations()...)
}

// listDocument is the body of a list.
func listDocument() apidesc.Body {
	return apidesc.Typed[listResponse]("ListChangeOrdersResponse",
		append([]apidesc.Declaration{apidesc.Named[orderResponse]("ChangeOrder")}, orderDeclarations()...)...)
}

// orderDeclarations name the types inside the document of a change order.
func orderDeclarations() []apidesc.Declaration {
	return []apidesc.Declaration{
		apidesc.Named[actorResponse]("ChangeOrderActor"),
		apidesc.Named[unitResponse]("ChangeOrderUnit"),
		apidesc.Named[revisionResponse]("ChangeOrderRevision"),
		apidesc.Named[closureResponse]("ChangeOrderClosure"),
		changeOrderStates(),
	}
}

// changeOrderStates declares the states of a change order. The set can grow,
// so it is an open enum: a client keeps a value that it does not know.
func changeOrderStates() apidesc.Declaration {
	states := changeorder.States()
	values := make([]string, 0, len(states))

	for _, s := range states {
		values = append(values, string(s))
	}

	return apidesc.DeclareOpenEnum[changeorder.State]("ChangeOrderState", values...)
}

// Operations returns the routes of this adapter that the description of the
// tool-neutral REST API holds.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for i := range h.routes {
		rt := &h.routes[i]
		actions := make([]string, 0, len(rt.NamespaceActions)+len(rt.Reads)+len(rt.Actions)+len(rt.Filters))
		namespaceActions := make([]string, 0, len(rt.NamespaceActions))

		for _, action := range rt.NamespaceActions {
			namespaceActions = append(namespaceActions, string(action))
		}

		actions = append(actions, namespaceActions...)

		for _, action := range slices.Concat(rt.Reads, rt.Actions, rt.Filters) {
			actions = append(actions, string(action))
		}

		rows = append(rows, apidesc.Row{
			Method: rt.Method, Path: rt.Path, Actions: actions, NamespaceActions: namespaceActions,
			Public: rt.Scope == ScopePublic, IdempotencyKey: rt.IdempotencyKey,
		})
	}

	return apidesc.Collect(rows, operationLabels())
}
