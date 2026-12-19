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
// An empty token or a server URL with no host is refused before the bind: no
// socket is made. A configuration that startHelper refuses stops and closes
// the listener before this function returns: no connection is served. The
// helper answers the git requests with git; the zero value gives no git
// credential.
func (s stepIdentity) startStepHelper(
	sDir string, server *url.URL, token string, git gitCredential,
) (*helperServer, error) {
	// Fail closed: check the configuration before the socket exists.
	if err := checkHelperTarget(server, token); err != nil {
		return nil, fmt.Errorf("start the helper: %w", err)
	}

	listener, err := s.bindHelper(sDir)
	if err != nil {
		return nil, err
	}

	h, err := startHelper(listener, s, server, token, git)
	if err != nil {
		return nil, fmt.Errorf("start the helper: %w", err)
	}

	return h, nil
}
