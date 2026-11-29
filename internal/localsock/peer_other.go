//go:build !linux && !darwin && !windows

package localsock

import (
	"errors"
	"net"
)

// Supported tells whether the daemon and the CLI use the socket. On the
// other systems they use the TCP address with the token, since the daemon
// cannot know the user of a peer there.
const Supported = false

func peerUser(net.Conn) (string, error) { return "", errors.ErrUnsupported }
