//go:build windows

package localsock

import (
	"errors"
	"fmt"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Supported tells whether the daemon and the CLI use the socket: AF_UNIX,
// which Windows has since Windows 10 1803.
const Supported = true

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID, _WSAIOR(IOC_VENDOR, 256):
// the process ID of the peer of an AF_UNIX socket.
const sioAFUnixGetPeerPID = 0x40000000 | 0x18000000 | 256

// peerUser is the SID of the user of the process at the other end of c.
func peerUser(c net.Conn) (string, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return "", errors.New("not a Unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return "", err
	}
	var pid uint32
	var ioErr error
	if err := raw.Control(func(fd uintptr) {
		var n uint32
		ioErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &n, nil, 0)
	}); err != nil {
		return "", err
	}
	if ioErr != nil {
		return "", fmt.Errorf("the process ID of the peer: %w", ioErr)
	}
	return processUser(pid)
}

// processUser is the SID of the user that the process pid runs as.
func processUser(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "", fmt.Errorf("the token of process %d: %w", pid, err)
	}
	defer tok.Close()
	return tokenUser(tok)
}

// currentUser is the SID of the user of this process, as peerUser tells it.
func currentUser() (string, error) {
	return tokenUser(windows.GetCurrentProcessToken())
}

func tokenUser(tok windows.Token) (string, error) {
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// restrict does nothing on Windows: the socket file is in the data
// directory, whose access the system gives its owner.
func restrict(string) error { return nil }
