package server

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"testing"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	mcpjobs "github.com/ikawaha/acron/gen/mcp_jobs"
	goa "goa.design/goa/v3/pkg"
)

// countAccess counts the calls of the interceptors by method, without
// calling the method.
type countAccess struct{ read, write map[string]int }

func (c countAccess) ReadAccess(_ context.Context, info genjobs.ReadAccessInfo, _ goa.Endpoint) (any, error) {
	c.read[info.Method()]++
	return nil, nil
}

func (c countAccess) WriteAccess(_ context.Context, info genjobs.WriteAccessInfo, _ goa.Endpoint) (any, error) {
	c.write[info.Method()]++
	return nil, nil
}

// Every method of the jobs service checks the role with one access: the
// ones that change or run something with WriteAccess, which are the MCP
// tools not marked read only (and dry_run_job, which runs the check of a
// job), each named for the audit as its tool, but those that are not tools
// (notTools).
func TestAccessOfMethods(t *testing.T) {
	c := countAccess{read: map[string]int{}, write: map[string]int{}}
	e := reflect.ValueOf(genjobs.NewEndpoints(fakeJobs{}, c)).Elem()
	if e.NumField() != len(genjobs.MethodNames) {
		t.Fatalf("%d endpoints, %d methods", e.NumField(), len(genjobs.MethodNames))
	}
	for i := range e.NumField() {
		ep := e.Field(i).Interface().(goa.Endpoint)
		func() {
			// An endpoint without access goes on to the method, which may
			// not take the empty payload: it is counted as no access.
			defer func() { recover() }()
			ep(context.Background(), nil)
		}()
	}
	var writes []string
	for i := range e.NumField() {
		m := e.Type().Field(i).Name
		if c.read[m]+c.write[m] != 1 {
			t.Errorf("%s: ReadAccess %d, WriteAccess %d; want one of them", m, c.read[m], c.write[m])
		}
		if c.write[m] == 1 {
			if actions[m] == "" {
				t.Errorf("%s: WriteAccess, but no action for the audit", m)
			}
			writes = append(writes, actions[m])
		}
	}
	// The methods that change or run something, named here once more, so
	// that a method of the REST API only (no tool to compare with) given
	// ReadAccess by mistake is told.
	want := []string{"Acknowledge", "Cancel", "Create", "CreateGroup", "Delete", "DeleteGroup", "DryRun", "Pause", "PauseJobs",
		"Rerun", "ResetItems", "Resume", "ResumeJobs", "Run", "Unacknowledge", "Update", "UpdateGroup"}
	var got []string
	for m, n := range c.write {
		if n > 0 {
			got = append(got, m)
		}
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the methods with WriteAccess:\n%v\nwant:\n%v", got, want)
	}
	if len(actions) != len(writes) {
		t.Errorf("actions of methods without WriteAccess: %v", actions)
	}

	res, err := mcpjobs.NewMCPAdapter(genjobs.NewEndpoints(fakeJobs{}, access{}), nil).ToolsList(context.Background(), &mcpjobs.ToolsListPayload{})
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	for _, tool := range res.Tools {
		ro := tool.Annotations != nil && tool.Annotations.ReadOnlyHint != nil && *tool.Annotations.ReadOnlyHint
		if !ro || tool.Name == "dry_run_job" {
			tools = append(tools, tool.Name)
		}
	}
	// The methods that change something but are not tools of MCP: a model is
	// not to acknowledge failures, which puts them out of sight.
	notTools := []string{"acknowledge_job", "unacknowledge_job"}
	writes = slices.DeleteFunc(writes, func(w string) bool { return slices.Contains(notTools, w) })
	for _, w := range notTools {
		if slices.Contains(tools, w) {
			t.Errorf("%s is a tool of MCP", w)
		}
	}
	sort.Strings(writes)
	sort.Strings(tools)
	if !reflect.DeepEqual(writes, tools) {
		t.Errorf("the methods with WriteAccess are\n%v\nbut the tools that change or run are\n%v", writes, tools)
	}
}

// A call with no identity is refused, even to read: every way to the
// methods gives one (the guard, the socket).
func TestAccessWithoutIdentity(t *testing.T) {
	e := genjobs.NewEndpoints(fakeJobs{}, access{})
	if _, err := e.List(context.Background(), &genjobs.ListPayload{}); errorStatus(err) != 403 {
		t.Errorf("list: %v", err)
	}
	if _, err := e.Run(context.Background(), &genjobs.RunPayload{Name: "x"}); errorStatus(err) != 403 {
		t.Errorf("run: %v", err)
	}
	ctx := WithIdentity(context.Background(), Identity{Kind: KindKey, Name: "ci", Role: "write"})
	if _, err := e.Run(ctx, &genjobs.RunPayload{Name: "x"}); err != nil {
		t.Errorf("run with write: %v", err)
	}
}
