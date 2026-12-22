package s3

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
)

// endpointCanary is the part of an endpoint that no error may show.
const endpointCanary = "canary-7f3a"

// secretEndpoints answers endpoints that hold a credential.
func secretEndpoints() []string {
	return []string{
		"https://s3.example/?token=" + endpointCanary,
		"https://s3.example/#" + endpointCanary,
		"https://%zz" + endpointCanary,
		fakecred.URL("https", "app", endpointCanary, "s3.example", ""),
	}
}

// TestSignerRefusesAnEndpointWithASecret sends each endpoint to the signer, as
// if the check of the flag had failed.
func TestSignerRefusesAnEndpointWithASecret(t *testing.T) {
	t.Parallel()

	for _, endpoint := range secretEndpoints() {
		var signer Signer

		signer.Bucket, signer.Region, signer.Endpoint = "bucket", "us-east-1", endpoint

		_, err := signer.URL("key")
		if !errors.Is(err, ErrInvalidEndpoint) || strings.Contains(err.Error(), endpointCanary) {
			t.Errorf("URL with endpoint %q = %v, want ErrInvalidEndpoint with no value", endpoint, err)
		}
	}
}

// TestEndpointTextHidesASecret sends each endpoint to the text of the open
// errors, as if both checks had failed.
func TestEndpointTextHidesASecret(t *testing.T) {
	t.Parallel()

	for _, endpoint := range secretEndpoints() {
		if got := endpointText(endpoint); strings.Contains(got, endpointCanary) {
			t.Errorf("endpointText(%q) = %q, want no secret", endpoint, got)
		}
	}

	if got := endpointText("https://s3.example:9000/base"); got != "https://s3.example:9000" {
		t.Errorf("endpointText = %q, want the scheme and the host", got)
	}
}
