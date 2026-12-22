//go:build !linux

package run

import (
	"fmt"
	"os"
)

// receiveFile refuses each message: the launcher runs steps with a step user on
// Linux only.
func receiveFile(int) (*os.File, error) {
	return nil, fmt.Errorf("%w: a step user needs Linux", ErrPlanFile)
}
