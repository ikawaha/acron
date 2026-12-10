package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	genjobs "github.com/ikawaha/acron/gen/jobs"
)

// fakeJobs is the jobs service of the tests: every method answers at once
// with an empty result, and tells whose call it served in fakeSeen. The
// requests reach it through the endpoints of Goa, as in the daemon, so the
// tests see the checks of access.
type fakeJobs struct{}

// fakeSeen is the identity of the last call fakeJobs served, as
// kind:name:role, and fakeMethod its method ("" for none since reset). No
// test of the package runs in parallel.
var fakeSeen, fakeMethod string

func seen(ctx context.Context, method string) {
	id := IdentityFrom(ctx)
	fakeSeen, fakeMethod = id.Kind+":"+id.Name+":"+id.Role, method
}

// mcpMeta is the _meta that MCP requests carry.
const mcpMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

// toolCall is the body of an MCP request that calls tool with the JSON
// object args.
func toolCall(tool, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `,` + mcpMeta + `}}`
}

// answered stands for any status of success in the tables of the tests:
// the fake service served the call.
const answered = -1

// codeIs reports whether got is want, or a success when want is answered.
func codeIs(got, want int) bool {
	if want == answered {
		return got >= 200 && got < 300
	}
	return got == want
}

var _ genjobs.Service = fakeJobs{}

func (fakeJobs) List(ctx context.Context, _ *genjobs.ListPayload) (*genjobs.JobList, error) {
	seen(ctx, "List")
	return &genjobs.JobList{Jobs: []*genjobs.Job{}, Counts: &genjobs.StateCounts{}, FileErrors: []*genjobs.FileError{}, Tags: []*genjobs.TagCount{}}, nil
}

func (fakeJobs) Get(ctx context.Context, _ *genjobs.GetPayload) (*genjobs.JobDetail, error) {
	seen(ctx, "Get")
	return &genjobs.JobDetail{}, nil
}

func (fakeJobs) Create(ctx context.Context, _ *genjobs.JobSpec) (*genjobs.Job, error) {
	seen(ctx, "Create")
	return &genjobs.Job{}, nil
}

func (fakeJobs) Update(ctx context.Context, _ *genjobs.UpdatePayload) (*genjobs.Job, error) {
	seen(ctx, "Update")
	return &genjobs.Job{}, nil
}

func (fakeJobs) Delete(ctx context.Context, _ *genjobs.DeletePayload) error {
	seen(ctx, "Delete")
	return nil
}

func (fakeJobs) Pause(ctx context.Context, _ *genjobs.PausePayload) (*genjobs.Job, error) {
	seen(ctx, "Pause")
	return &genjobs.Job{}, nil
}

func (fakeJobs) Resume(ctx context.Context, _ *genjobs.ResumePayload) (*genjobs.Job, error) {
	seen(ctx, "Resume")
	return &genjobs.Job{}, nil
}

func (fakeJobs) Acknowledge(ctx context.Context, _ *genjobs.AcknowledgePayload) (*genjobs.Job, error) {
	seen(ctx, "Acknowledge")
	return &genjobs.Job{}, nil
}

func (fakeJobs) Unacknowledge(ctx context.Context, _ *genjobs.UnacknowledgePayload) (*genjobs.Job, error) {
	seen(ctx, "Unacknowledge")
	return &genjobs.Job{}, nil
}

func (fakeJobs) PauseJobs(ctx context.Context, _ *genjobs.PauseJobsPayload) (*genjobs.BulkResult, error) {
	seen(ctx, "PauseJobs")
	return &genjobs.BulkResult{}, nil
}

func (fakeJobs) ResumeJobs(ctx context.Context, _ *genjobs.JobSelector) (*genjobs.BulkResult, error) {
	seen(ctx, "ResumeJobs")
	return &genjobs.BulkResult{}, nil
}

func (fakeJobs) Run(ctx context.Context, p *genjobs.RunPayload) (*genjobs.Run, error) {
	seen(ctx, "Run")
	if p.Name == "missing" {
		return nil, genjobs.MakeNotFound(errors.New("no job has the name"))
	}
	return &genjobs.Run{Trigger: "manual", Status: "queued", StartedAt: "2026-12-03T09:00:00+09:00"}, nil
}

func (fakeJobs) Rerun(ctx context.Context, _ *genjobs.RerunPayload) (*genjobs.Run, error) {
	seen(ctx, "Rerun")
	return &genjobs.Run{}, nil
}

func (fakeJobs) DryRun(ctx context.Context, _ *genjobs.DryRunPayload) (*genjobs.DryRun, error) {
	seen(ctx, "DryRun")
	return &genjobs.DryRun{}, nil
}

func (fakeJobs) ListItems(ctx context.Context, _ *genjobs.ListItemsPayload) (*genjobs.ListItemsResult, error) {
	seen(ctx, "ListItems")
	return &genjobs.ListItemsResult{}, nil
}

func (fakeJobs) ResetItems(ctx context.Context, _ *genjobs.ResetItemsPayload) (*genjobs.ResetItemsResult, error) {
	seen(ctx, "ResetItems")
	return &genjobs.ResetItemsResult{}, nil
}

func (fakeJobs) Cancel(ctx context.Context, _ *genjobs.CancelPayload) error {
	seen(ctx, "Cancel")
	return nil
}

func (fakeJobs) Log(ctx context.Context, _ *genjobs.LogPayload) (*genjobs.RunLog, error) {
	seen(ctx, "Log")
	return &genjobs.RunLog{}, nil
}

func (fakeJobs) ListRuns(ctx context.Context, _ *genjobs.ListRunsPayload) (*genjobs.RunList, error) {
	seen(ctx, "ListRuns")
	return &genjobs.RunList{}, nil
}

func (fakeJobs) ListQueue(ctx context.Context, _ *genjobs.ListQueuePayload) (*genjobs.Queue, error) {
	seen(ctx, "ListQueue")
	return &genjobs.Queue{}, nil
}

func (fakeJobs) ListTimeline(ctx context.Context, _ *genjobs.ListTimelinePayload) (*genjobs.Timeline, error) {
	seen(ctx, "ListTimeline")
	return &genjobs.Timeline{}, nil
}

func (fakeJobs) ListGroups(ctx context.Context) (*genjobs.GroupList, error) {
	seen(ctx, "ListGroups")
	return &genjobs.GroupList{}, nil
}

func (fakeJobs) GetGroup(ctx context.Context, _ *genjobs.GetGroupPayload) (*genjobs.Group, error) {
	seen(ctx, "GetGroup")
	return &genjobs.Group{}, nil
}

func (fakeJobs) CreateGroup(ctx context.Context, _ *genjobs.CreateGroupPayload) (*genjobs.Group, error) {
	seen(ctx, "CreateGroup")
	return &genjobs.Group{}, nil
}

func (fakeJobs) UpdateGroup(ctx context.Context, _ *genjobs.UpdateGroupPayload) (*genjobs.Group, error) {
	seen(ctx, "UpdateGroup")
	return &genjobs.Group{}, nil
}

func (fakeJobs) DeleteGroup(ctx context.Context, _ *genjobs.DeleteGroupPayload) error {
	seen(ctx, "DeleteGroup")
	return nil
}

func (fakeJobs) ListEvents(ctx context.Context, _ *genjobs.ListEventsPayload) (*genjobs.EventList, error) {
	seen(ctx, "ListEvents")
	return &genjobs.EventList{}, nil
}

func (fakeJobs) ListToolErrors(ctx context.Context, _ *genjobs.ListToolErrorsPayload) (*genjobs.ToolErrorList, error) {
	seen(ctx, "ListToolErrors")
	return &genjobs.ToolErrorList{}, nil
}

func (fakeJobs) PreviewSchedule(ctx context.Context, _ *genjobs.Schedule) (*genjobs.SchedulePreview, error) {
	seen(ctx, "PreviewSchedule")
	return &genjobs.SchedulePreview{}, nil
}

func (fakeJobs) Audit(ctx context.Context, _ *genjobs.AuditPayload) (*genjobs.AuditList, error) {
	seen(ctx, "Audit")
	return &genjobs.AuditList{Entries: []*genjobs.AuditEntry{}}, nil
}

func (fakeJobs) Status(ctx context.Context) (*genjobs.Status, error) {
	seen(ctx, "Status")
	return &genjobs.Status{}, nil
}

// setMCPHeaders sets the headers of the HTTP transport of MCP that a client
// sends with body, read as the relay of acron reads it: the server refuses a
// message whose headers do not match it.
func setMCPHeaders(r *http.Request, body string) {
	var e struct {
		Method string `json:"method"`
		Params struct {
			Name *string `json:"name"`
		} `json:"params"`
	}
	json.Unmarshal([]byte(body), &e)
	r.Header.Set("Accept", "application/json, text/event-stream") // as Claude Code
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	if e.Method != "" {
		r.Header.Set("Mcp-Method", e.Method)
	}
	if e.Method == "tools/call" && e.Params.Name != nil {
		r.Header.Set("Mcp-Name", *e.Params.Name)
	}
}
