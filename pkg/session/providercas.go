package session

import (
	"fmt"
	"regexp"
	"strings"

	"opendustpan.org/opendustpan/pkg/egress"
)

// casBindingPrefix starts the binding of a CAS provider, so that the binding
// of a CAS server is never the binding of another kind of provider.
const casBindingPrefix = "cas:"

// casAttributePattern is the allowlist of the name of the subject attribute:
// a letter, then up to 63 letters, digits, "_", "." and "-".
var casAttributePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

// hasCAS reports whether p is a CAS provider.
func (p Provider) hasCAS() bool {
	return p.CASServerURL != "" || p.CASSubjectAttribute != ""
}

// validateNoCAS returns ErrInvalidProvider when p, which is not in ModeCAS, has a
// CAS setting.
func (p ProviderConfig) validateNoCAS() error {
	if p.CASServerURL != "" || p.CASSubjectAttribute != "" {
		return fmt.Errorf("%w: only a provider in the mode %q has CAS settings", ErrInvalidProvider, ModeCAS)
	}

	return nil
}

// validateCASMode checks the CAS settings of p, which is in ModeCAS, and
// refuses an issuer and OAuth settings.
func (p ProviderConfig) validateCASMode() error {
	if p.Issuer != "" || !p.OAuth.isZero() {
		return fmt.Errorf("%w: a provider in the mode %q has no issuer and no OAuth endpoints or claims",
			ErrInvalidProvider, ModeCAS)
	}

	return validateCAS(p.CASServerURL, p.CASSubjectAttribute)
}

// validate returns ErrInvalidProvider when p is not valid, or when it is a CAS
// provider whose server URL the egress rules of a refuse, for example a private
// or a loopback address, or when the server has no public URL with https. No
// sign-in through such a provider can work.
//
// Defense in depth: the CAS method checks both URLs again when the server makes the
// method, and the address when a connection opens. This check does not see the
// address of a host name and does not replace them. It stays so that the API
// never stores a URL that the server must not call.
func (a *ProviderAdmin) validate(p ProviderConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}

	if p.Mode != ModeCAS {
		return nil
	}

	if !strings.HasPrefix(a.publicURL, schemeHTTPS+"://") {
		return fmt.Errorf("%w: a CAS provider needs a public URL with https: set --public-url "+
			"(DUSTPAN_PUBLIC_URL) and start the server again", ErrInvalidProvider)
	}

	if err := a.casEgress.CheckURL(p.CASServerURL, egress.HTTPSOnly); err != nil {
		return fmt.Errorf("%w: the CAS server URL: %w (--cas-allowed-ranges can open a private-network range)",
			ErrInvalidProvider, err)
	}

	return nil
}

// validateCAS returns ErrInvalidProvider when the server URL is not an absolute
// https URL with no user information, query or fragment, or when the subject
// attribute is not a name of the allowlist.
func validateCAS(serverURL, attribute string) error {
	switch {
	case CheckIssuer(serverURL) != nil || !strings.HasPrefix(serverURL, schemeHTTPS+"://"):
		// CheckIssuer lets http pass on a loopback host. A CAS ticket never
		// goes over plain HTTP. The text never holds the URL, because the URL
		// can hold a password.
		return fmt.Errorf("%w: the CAS server URL must be an absolute https URL with no user information, "+
			"no query and no fragment", ErrInvalidProvider)
	case !casAttributePattern.MatchString(attribute):
		return fmt.Errorf("%w: the subject attribute is required and must match %s", ErrInvalidProvider,
			casAttributePattern)
	default:
		return nil
	}
}

// casBinding returns what identifies the people of a CAS server: its URL in the
// form of NormalizeIssuer and the subject attribute. Another attribute gives
// other subjects, so it is another binding.
func casBinding(serverURL, attribute string) string {
	return casBindingPrefix + NormalizeIssuer(serverURL) + "#" + attribute
}

// casChangedError is the refusal of a CAS provider whose server URL or
// subject attribute is not the one that the store recorded for its ID. Its
// text is one sentence that names the provider ID, both bindings and the fix.
type casChangedError struct {
	id, recorded, configured string
}

func (e casChangedError) Error() string {
	return fmt.Sprintf("sign-in provider %q identifies its people with %q in the database and with %q in the "+
		"request, so set the CAS server URL and the subject attribute back, or use a new provider ID only if "+
		"the CAS server changed", e.id, e.recorded, e.configured)
}

// Unwrap returns ErrIssuerChanged.
func (casChangedError) Unwrap() error { return ErrIssuerChanged }
