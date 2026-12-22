//go:build linux

package run

import (
	"fmt"
	"os"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// receiveFile reads the one message of the step child from the channel fd and
// returns the open file in it. The message has the byte stepchild.FilePayload
// and one SCM_RIGHTS descriptor. The launcher refuses any other message and any
// second message, and closes every descriptor that it received then. The caller
// checks the file.
//
// The child has ended and the launcher has closed its copy of the child end
// before this call, so a read of an empty channel ends with no data.
func receiveFile(fd int) (*os.File, error) {
	c := realSock()

	// One byte more than the good message, so that a longer message is seen.
	buf := make([]byte, len([]byte{stepchild.FilePayload})+1)
	oob := make([]byte, syscall.CmsgSpace(maxReceivedFDs*fdBytes))

	n, oobn, flags, err := c.recvmsg(fd, buf, oob, syscall.MSG_CMSG_CLOEXEC|syscall.MSG_DONTWAIT)
	if err != nil {
		return nil, fmt.Errorf("%w: receive: %w", ErrPlanFile, err)
	}

	m, err := parseMessage(oob[:oobn])
	if err == nil && (flags&(syscall.MSG_CTRUNC|syscall.MSG_TRUNC) != 0 || n != 1 || buf[0] != stepchild.FilePayload ||
		!m.rights || len(m.fds) != 1) {
		err = errFileMessage
	}

	if err == nil {
		err = c.checkNoSecondMessage(fd)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPlanFile, c.closeAll(m.fds, err))
	}

	return os.NewFile(uintptr(m.fds[0]), "plan"), nil
}
