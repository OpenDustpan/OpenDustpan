//go:build !linux

package sweephelper

import "errors"

// errUnsupported reports a platform with no sweep helper. Only Linux has the
// step user path that starts the helper.
var errUnsupported = errors.New("the sweep helper runs on Linux only")

// Real returns an error: this platform has no sweep helper.
func Real() (System, error) {
	return System{}, errUnsupported
}
