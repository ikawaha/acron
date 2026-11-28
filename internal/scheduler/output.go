package scheduler

import (
	"fmt"
	"io"
	"os"
	"sync"
)

// minTail is the least of the end of the output a log keeps, even when the
// file is already at the limit.
const minTail = 64 << 10

// capWriter writes the output of a run to its log, up to a limit: past it,
// it keeps the beginning and the end, and leaves out what is between. The
// end is held until Close.
type capWriter struct {
	mu      sync.Mutex
	w       io.Writer
	head    int64  // what may still be written as the beginning
	tail    []byte // the end so far, a ring of tailMax bytes once full
	start   int    // where the ring begins once full
	tailMax int
	omitted int64
}

// newCapWriter writes to the log f, which already holds what was written
// before (by the check of the run): the log stays within limit bytes, but
// for the line that tells what was left out. A limit of 0 or less is none.
func newCapWriter(f *os.File, limit int64) *capWriter {
	if limit <= 0 {
		return &capWriter{w: f, head: -1}
	}
	room := limit
	if fi, err := f.Stat(); err == nil {
		room -= fi.Size()
	}
	head := room / 2
	tail := max(room-head, minTail)
	if head < 0 {
		head = 0
	}
	return &capWriter{w: f, head: head, tailMax: int(tail)}
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if c.head < 0 { // no limit
		return c.w.Write(p)
	}
	if c.head > 0 {
		k := min(int64(len(p)), c.head)
		if _, err := c.w.Write(p[:k]); err != nil {
			return 0, err
		}
		c.head -= k
		p = p[k:]
	}
	c.keep(p)
	return n, nil
}

// keep adds p to the end held, dropping the oldest bytes past tailMax.
func (c *capWriter) keep(p []byte) {
	if len(p) == 0 {
		return
	}
	if len(p) >= c.tailMax {
		c.omitted += int64(len(c.tail)) + int64(len(p)-c.tailMax)
		c.tail = append(c.tail[:0], p[len(p)-c.tailMax:]...)
		c.start = 0
		return
	}
	if room := c.tailMax - len(c.tail); room > 0 {
		k := min(room, len(p))
		c.tail = append(c.tail, p[:k]...)
		p = p[k:]
	}
	for len(p) > 0 { // the ring is full: write over the oldest
		k := copy(c.tail[c.start:], p)
		c.omitted += int64(k)
		c.start = (c.start + k) % c.tailMax
		p = p[k:]
	}
}

// Close writes the end held, after a line that tells how much was left
// out, if any. It does not close the log.
func (c *capWriter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tail) == 0 {
		return nil
	}
	if c.omitted > 0 {
		if _, err := fmt.Fprintf(c.w, "\n== %s of output left out (the log keeps its beginning and its end) ==\n", sizeText(c.omitted)); err != nil {
			return err
		}
	}
	if _, err := c.w.Write(c.tail[c.start:]); err != nil {
		return err
	}
	if _, err := c.w.Write(c.tail[:c.start]); err != nil {
		return err
	}
	c.tail, c.start = c.tail[:0], 0
	return nil
}

// Truncated tells whether some of the output was left out.
func (c *capWriter) Truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.omitted > 0
}

// sizeText is a size in bytes in a few characters, such as 12.3 MiB.
func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
