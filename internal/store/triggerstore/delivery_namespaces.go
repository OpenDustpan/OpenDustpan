package triggerstore

import "opendustpan.org/opendustpan/pkg/namespace"

// DueNamespace identifies a candidate for a fenced claim. It grants no authority.
type DueNamespace struct {
	ID   namespace.ID
	Name namespace.Name
}

// DueCursor marks the place of a round. Its zero value starts at the first
// namespace. Only a DuePage gives the next one. It holds the stored bytes, so
// a round also moves past a damaged namespace.
type DueCursor string

// DueRound asks for the next namespaces with a due delivery. Home limits it
// to the namespaces that this installation can write.
type DueRound struct {
	Home  namespace.InstallationName
	After DueCursor
	Limit int
}

// Check validates the request without a raw value in the error.
func (r DueRound) Check() error {
	const maxPageLimit = 1001 // Same bound as namespace page queries.
	if r.Limit < 1 || r.Limit > maxPageLimit {
		return namespace.ErrInvalidPage
	}

	if _, err := namespace.ParseInstallationName(r.Home.String()); err != nil {
		return namespace.ErrInvalidInstallationName
	}

	return nil
}

// DuePage is one page of a round. Damaged counts the namespaces of the page
// whose stored ID or name is not valid. They get no turn. The caller must log
// a count above zero.
type DuePage struct {
	Namespaces []DueNamespace
	Damaged    int
	Next       DueCursor
}

// Add puts one stored namespace on the page. A damaged one adds to the count
// only, so that it cannot stop the turn of the others.
func (p *DuePage) Add(id, name string) {
	p.Next = DueCursor(id)

	nsID, idErr := namespace.ParseID(id)
	nsName, nameErr := namespace.ParseName(name)

	if idErr != nil || nameErr != nil {
		p.Damaged++

		return
	}

	p.Namespaces = append(p.Namespaces, DueNamespace{ID: nsID, Name: nsName})
}
