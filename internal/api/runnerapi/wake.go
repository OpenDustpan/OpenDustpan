package runnerapi

import "opendustpan.org/opendustpan/pkg/durable"

// Stores without local signals still get the immediate claim and the timer.
type startSource interface {
	SubscribeStarts(kinds []durable.Kind) (<-chan struct{}, func())
}

func (h *Handler) subscribe(kinds []durable.Kind) (<-chan struct{}, func()) {
	if s, ok := h.operations.(startSource); ok {
		return s.SubscribeStarts(kinds)
	}
	return nil, func() {}
}
