package run

import (
	"fmt"
	"net/url"
)

// startStepHelper binds the socket helper.sock in the directory of a step and
// starts the helper server on it. With a step user, bindHelper starts the bind
// operation of the step child and receives the listener over its standard
// output; receiveListener checks the listener before this function uses it.
// This function adds no check of its own on the listener.
//
// A refused configuration of the server closes the listener: no connection is
// served.
//
// Nothing outside the tests calls startStepHelper yet.
func (s stepIdentity) startStepHelper(sDir string, server *url.URL, token string) (*helperServer, error) {
	listener, err := s.bindHelper(sDir)
	if err != nil {
		return nil, err
	}

	h, err := startHelper(listener, s, server, token)
	if err != nil {
		return nil, fmt.Errorf("start the helper: %w", err)
	}

	return h, nil
}
