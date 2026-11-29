// Package localsock is the Unix domain socket by which the CLI and the MCP
// relay talk to the daemon. Only the user who runs the daemon can use it:
// the socket is in the data directory (0700), and the daemon closes the
// connections of other users, by the user the system tells of the peer (its
// uid on macOS and Linux, the SID of its process on Windows). The clients
// check the daemon the same way. The clients send no token over it, so that
// a process that listens on the TCP port before the daemon does gets nothing
// from them.
package localsock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"
)

// Name is the file name of the socket in the data directory.
const Name = "acron.sock"

// maxPath is the longest path a Unix socket can have on the systems acron
// runs on (sun_path is 104 bytes on macOS, with the NUL at the end; 108 on
// Linux and Windows).
const maxPath = 103

// Listen listens on the socket at path, for connections of the user who
// runs the daemon only. A socket file left by a daemon that stopped is
// removed; one that a running daemon answers on is an error.
func Listen(path string, log *slog.Logger) (net.Listener, error) {
	if !Supported {
		return nil, errors.ErrUnsupported
	}
	if len(path) > maxPath {
		return nil, fmt.Errorf("socket path %s is longer than %d bytes; set ACRON_HOME to a shorter directory", path, maxPath)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, fmt.Errorf("another acron daemon answers on %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove the old socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := restrict(path); err != nil {
		ln.Close()
		return nil, err
	}
	me, err := currentUser()
	if err != nil {
		ln.Close()
		return nil, err
	}
	return &peerListener{Listener: ln, user: me, log: log}, nil
}

// Dial connects to the socket at path, and makes sure that the process
// listening on it runs as the same user: a socket that another user put in
// place of the daemon's (where the data directory lets others write) gets
// nothing, and cannot answer as the daemon.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	me, err := currentUser()
	if err != nil {
		return nil, err
	}
	return dial(ctx, path, me)
}

func dial(ctx context.Context, path, user string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	peer, err := peerUser(c)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("cannot know the user of the process on %s: %w", path, err)
	}
	if peer != user {
		c.Close()
		return nil, fmt.Errorf("the process on %s runs as another user (%s), not as the acron daemon of this user", path, peer)
	}
	return c, nil
}

// peerListener accepts only the connections of the user user.
type peerListener struct {
	net.Listener
	user string
	log  *slog.Logger
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		peer, err := peerUser(c)
		if err == nil && peer == l.user {
			return c, nil
		}
		if l.log != nil {
			if err != nil {
				l.log.Warn("closed a connection to the socket whose user cannot be known", "err", err)
			} else {
				l.log.Warn("closed a connection to the socket from another user", "user", peer)
			}
		}
		c.Close()
	}
}
