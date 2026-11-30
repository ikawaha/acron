package localsock

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func shortDir(t *testing.T) string {
	t.Helper()
	// t.TempDir can be too long for a socket path on macOS.
	d, err := os.MkdirTemp("", "acs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestListen(t *testing.T) {
	if !Supported {
		t.Skip("no socket on this system")
	}
	path := filepath.Join(shortDir(t), Name)
	// A file left by a daemon that stopped is replaced.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no mode bits for it: the data directory restricts it.
	if runtime.GOOS != "windows" && (fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0) {
		t.Errorf("mode = %v", fi.Mode())
	}

	// The same user is accepted.
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		c.Write([]byte("hi"))
		c.Close()
	}()
	c, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	// Read the two bytes, not until EOF: on Windows the close of the other
	// end has been seen to arrive late over AF_UNIX, which hung the test.
	c.SetDeadline(time.Now().Add(10 * time.Second))
	b := make([]byte, 2)
	_, err = io.ReadFull(c, b)
	c.Close()
	if err != nil || string(b) != "hi" {
		t.Errorf("read %q, %v", b, err)
	}

	// A second daemon does not take the socket of a running one.
	if _, err := Listen(path, nil); err == nil || !strings.Contains(err.Error(), "another acron") {
		t.Errorf("second Listen: %v", err)
	}
}

func TestPeerOtherUser(t *testing.T) {
	if !Supported {
		t.Skip("no socket on this system")
	}
	path := filepath.Join(shortDir(t), Name)
	ln, err := Listen(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// Make the listener expect another user: the connection is closed
	// without being handed to the server.
	ln.(*peerListener).user = "another user"
	accepted := make(chan struct{})
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
			close(accepted)
		}
	}()
	c, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	// Returns when the listener closes it, or at the deadline where the
	// close arrives late (Windows): either way nothing is read.
	c.SetDeadline(time.Now().Add(10 * time.Second))
	b, _ := io.ReadAll(c)
	c.Close()
	if len(b) != 0 {
		t.Errorf("read %q", b)
	}
	select {
	case <-accepted:
		t.Error("the connection of another user was accepted")
	default:
	}
}

func TestLongPath(t *testing.T) {
	if !Supported {
		t.Skip("no socket on this system")
	}
	if _, err := Listen("/"+strings.Repeat("a", 200)+"/"+Name, nil); err == nil || !strings.Contains(err.Error(), "longer") {
		t.Errorf("err = %v", err)
	}
}

// TestDialOtherUser: a client does not talk to a socket on which a process
// of another user listens.
func TestDialOtherUser(t *testing.T) {
	if !Supported {
		t.Skip("no socket on this system")
	}
	path := filepath.Join(shortDir(t), Name)
	ln, err := Listen(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	// The listener runs as this user: expecting another one stands for a
	// socket of another user.
	_, err = dial(context.Background(), path, "another user")
	if err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("dial: %v", err)
	}
	c, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatalf("Dial of this user: %v", err)
	}
	c.Close()
}

// TestCurrentUser: the user of a connection of this process is this
// process's user, as the daemon compares them.
func TestCurrentUser(t *testing.T) {
	if !Supported {
		t.Skip("no socket on this system")
	}
	me, err := currentUser()
	if err != nil || me == "" {
		t.Fatalf("currentUser = %q, %v", me, err)
	}
	path := filepath.Join(shortDir(t), Name)
	ln, err := Listen(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.(*peerListener).Listener.Accept()
		if err != nil {
			got <- err.Error()
			return
		}
		defer c.Close()
		u, err := peerUser(c)
		if err != nil {
			got <- err.Error()
			return
		}
		got <- u
	}()
	c, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if u := <-got; u != me {
		t.Errorf("peer = %q, want %q", u, me)
	}
}
