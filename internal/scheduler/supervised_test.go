package scheduler

import (
	"os"
	"testing"

	"github.com/ikawaha/acron/internal/supervise"
)

// The test binary is acron supervise too, for the runs under a supervisor.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == "supervise" {
		os.Exit(supervise.Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// supervisors are the ways the tests run the processes of runs, by name:
// from the daemon (Runner.Supervisor empty), and under a supervisor (this
// test binary) where there are supervisors.
func supervisors() map[string]string {
	m := map[string]string{"direct": ""}
	if supervise.Supported {
		m["supervised"] = os.Args[0]
	}
	return m
}

// setSupervisor has the runner of s run processes under supervisor (empty:
// from the daemon).
func setSupervisor(s *Scheduler, supervisor string) {
	s.runner.(*Runner).Supervisor = supervisor
}
