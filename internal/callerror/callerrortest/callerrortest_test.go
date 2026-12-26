package callerrortest_test

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/callerror/callerrortest"
)

// TestEachPeerIsHostile calls each peer with a plain client. A case whose secret
// the plain client does not quote proves nothing about another client.
func TestEachPeerIsHostile(t *testing.T) {
	t.Parallel()

	for _, c := range callerrortest.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			peer := c.Start(t)
			tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: peer.Roots}}
			t.Cleanup(tr.CloseIdleConnections)

			err := plainCall(t, &http.Client{Transport: tr}, peer.URL)
			if err == nil {
				t.Fatal("the plain client gives no error")
			}

			if got := callerrortest.Holds(err.Error(), peer.Secret); got != c.Quoted {
				t.Errorf("the plain client quotes the secret: %t, want %t: %v", got, c.Quoted, err)
			}
		})
	}
}

// plainCall sends a GET and reads the answer.
func plainCall(t *testing.T, client *http.Client, url string) error {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}

	_, err = io.Copy(io.Discard, resp.Body)

	return errors.Join(err, resp.Body.Close())
}
