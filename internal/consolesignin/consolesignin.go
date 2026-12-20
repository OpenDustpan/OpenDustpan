// Package consolesignin names the condition that decides whether an
// installation has a console sign-in. The server computes the condition one
// time at start. The API shows it, the local-user policy shows it as the
// source of a password sign-in that is off, and the audit log names it when
// the server does not ask for a fresh step because no console sign-in exists.
package consolesignin

// Condition is the condition that decides whether the installation has a
// console sign-in. Three values turn the sign-in on, and four values are the
// causes of no sign-in.
type Condition string

// The conditions that turn the console sign-in on.
const (
	// Provider means that the configuration names an identity provider.
	Provider Condition = "provider"
	// Dev means that the server runs the dev sign-in of opendustpan dev.
	Dev Condition = "dev"
	// Stored means that the store keeps sessions and sign-in providers, and
	// the public URL is usable.
	Stored Condition = "stored"
)

// The causes of no console sign-in. The server checks them in this order and
// gives the first one that applies, so the cause is the first thing to fix.
const (
	// NoProviders means that the store of the server keeps no sign-in
	// providers.
	NoProviders Condition = "store-keeps-no-providers"
	// NoSessions means that the store of the server keeps no console sessions
	// or no session policy.
	NoSessions Condition = "store-keeps-no-sessions"
	// NoPublicURL means that the server has no public URL.
	NoPublicURL Condition = "no-public-url"
	// PublicURLNotUsable means that the public URL does not parse, or is not
	// https and not http on a loopback host.
	PublicURLNotUsable Condition = "public-url-not-usable"
)

// On reports whether c turns the console sign-in on. Each value that is not
// one of the three conditions of a sign-in, the empty value included, is
// off: an unknown value fails closed.
func (c Condition) On() bool {
	return c == Provider || c == Dev || c == Stored
}

// Off reports whether c is one of the four known causes of no console
// sign-in.
func (c Condition) Off() bool {
	return c == NoProviders || c == NoSessions || c == NoPublicURL || c == PublicURLNotUsable
}
