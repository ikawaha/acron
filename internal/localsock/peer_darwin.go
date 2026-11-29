package localsock

import (
	"errors"
	"net"
	"strconv"

	"golang.org/x/sys/unix"
)

// Supported tells whether the daemon and the CLI use the socket.
const Supported = true

// peerUser is the uid of the process at the other end of c.
func peerUser(c net.Conn) (string, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return "", errors.New("not a Unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return "", err
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return "", err
	}
	if credErr != nil {
		return "", credErr
	}
	return strconv.Itoa(int(cred.Uid)), nil
}
