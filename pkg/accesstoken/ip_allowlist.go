package accesstoken

import (
	"context"
	"net/netip"

	"opendustpan.org/opendustpan/pkg/identity"
)

// AddressDeniedError gives the audit writer the ID of the refused token.
type AddressDeniedError struct{ TokenID string }

func (*AddressDeniedError) Error() string { return "the address is outside the token IP allowlist" }
func (*AddressDeniedError) Unwrap() error { return identity.ErrDenied }

type (
	addressKey   struct{}
	tokenAddress struct {
		addr    netip.Addr
		enabled bool
	}
)

// WithTokenAddress passes the resolved client address and the installation
// switch to AuthenticateToken for one request.
func WithTokenAddress(ctx context.Context, addr netip.Addr, enabled bool) context.Context {
	return context.WithValue(ctx, addressKey{}, tokenAddress{addr: addr, enabled: enabled})
}

func checkTokenAddress(ctx context.Context, t Token) error {
	// Defense in depth: the store returns an error with such a token, and the
	// service refuses it. This check stays so that a caller that drops the error
	// cannot read the missing list as "every address". It does not rely on
	// either of them.
	if t.unreadableIPAllowlist {
		return &AddressDeniedError{TokenID: t.ID}
	}

	if t.ipAllowlist.IsEmpty() {
		return nil
	}

	// Defense in depth: a caller that omits the request check cannot use
	// a restricted token. Only an explicit switch value can disable the check.
	source, ok := ctx.Value(addressKey{}).(tokenAddress)
	if !ok || (source.enabled && !t.ipAllowlist.Contains(source.addr)) {
		return &AddressDeniedError{TokenID: t.ID}
	}
	return nil
}
