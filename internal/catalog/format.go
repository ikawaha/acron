package catalog

import (
	"fmt"

	"github.com/ikawaha/acron/internal/store"
)

// Decode reads the file of the job name and checks the job as the daemon
// does when it reads the file, but for what needs the daemon: the blackouts
// of its groups, and the time of a once schedule.
func Decode(name string, b []byte) (*store.Job, error) { return decodeFile(name, b, true) }

// decodeFile is Decode; without checkWorkdir, it does not look whether the
// workdir is a directory on this machine.
func decodeFile(name string, b []byte, checkWorkdir bool) (*store.Job, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("job name %q: use a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", name)
	}
	j, err := decode(name, b)
	if err != nil {
		return nil, err
	}
	if err := validate(j, checkWorkdir); err != nil {
		return nil, err
	}
	if j.ID < 0 {
		return nil, fmt.Errorf("id %d: leave it out, and acron gives the job one", j.ID)
	}
	return j, nil
}

// Format returns the file of the job name in the form acron writes it, as
// when it changes the job: the values written in another way, such as a
// duration, are written as acron writes them, and the comments and the
// order of the fields stay. It returns an error, and nothing, for a file the
// daemon cannot use. Without checkWorkdir, it does not look whether the
// workdir is a directory on this machine, as for files checked elsewhere,
// such as in CI.
// It returns the job too.
func Format(name string, b []byte, checkWorkdir bool) (*store.Job, []byte, error) {
	j, err := decodeFile(name, b, checkWorkdir)
	if err != nil {
		return nil, nil, err
	}
	out, err := encode(j, b)
	return j, out, err
}

// FormatGroup is Format for the file of the group name.
func FormatGroup(name string, b []byte) (*store.Group, []byte, error) {
	if !ValidName(name) {
		return nil, nil, fmt.Errorf("group name %q: use a-z, 0-9, _ and -, up to 64 characters, starting with a letter or digit", name)
	}
	g, err := decodeGroup(name, b)
	if err != nil {
		return nil, nil, err
	}
	out, err := encodeValue(groupFileOf(g), b, nil)
	return g, out, err
}
