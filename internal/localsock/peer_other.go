//go:build !linux && !darwin

package localsock

import (
	"errors"
	"net"
)

// Supported tells whether the daemon and the CLI use the socket. On the
// other systems (Windows among them) they use the TCP address with the
// token, since the daemon cannot know the user of a peer there.
const Supported = false

func peerUID(net.Conn) (int, error) { return 0, errors.ErrUnsupported }
