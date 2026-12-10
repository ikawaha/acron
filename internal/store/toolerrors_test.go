package store

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// A finished run keeps the calls of tools it made and those that failed,
// which go with it.
func TestToolErrors(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	j := newJob(t, st, time.Now())
	r := &Run{JobID: j.ID, Trigger: TriggerManual, Status: StatusRunning, StartedAt: time.Unix(time.Now().Unix(), 0)}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	fin := time.UnixMilli(time.Now().UnixMilli())
	at := fin.Add(-time.Second)
	want := []ToolError{
		{At: at, Tool: "Bash", Call: "Bash(ls /x)", Message: "Exit code 1 ls: /x: No such file or directory"},
		{At: fin, Item: "o/r#1", Tool: "Edit", Call: "Edit(/w/a.go)", Message: "String to replace not found in file."},
	}
	r.Status, r.FinishedAt, r.ToolCalls, r.FailedToolCalls = StatusSuccess, &fin, 12, 3
	r.ToolErrors = []ToolError{want[0], want[1]}
	r.ToolErrors[1].At = time.Time{} // told no time: the end of the run
	if err := st.FinishRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ToolCalls != 12 || got.FailedToolCalls != 3 || got.ToolErrors != nil {
		t.Errorf("run = %+v", got)
	}
	errs, err := st.RunToolErrors(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(errs, want) {
		t.Errorf("errors:\n got %+v\nwant %+v", errs, want)
	}

	// Finished again, it keeps the errors of then only.
	r.ToolErrors = want[:1]
	if err := st.FinishRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if errs, _ := st.RunToolErrors(ctx, r.ID); len(errs) != 1 {
		t.Errorf("errors after finishing again: %+v", errs)
	}

	// They go with the run.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM runs WHERE id=?`, r.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tool_errors`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d errors left with the run gone (%v)", n, err)
	}
}
