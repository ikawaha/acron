package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	mcpjobs "github.com/ikawaha/acron/gen/mcp_jobs"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
	goa "goa.design/goa/v3/pkg"
)

// access lets in the calls of the methods of the jobs service by the role
// of the identity of their request (see the ReadAccess and WriteAccess of
// the design). The REST API and the MCP tools reach the methods through the
// same endpoints, so the check is made once, on the request as Goa decoded
// it: no part of the daemon reads the request otherwise to decide.
type access struct{}

var _ genjobs.ServerInterceptors = access{}

// ReadAccess lets in a request with an identity: the guard of the TCP
// address and the socket give every request one, so a request without one
// came by a way that checked nobody.
func (access) ReadAccess(ctx context.Context, info genjobs.ReadAccessInfo, next goa.Endpoint) (any, error) {
	if IdentityFrom(ctx).Role == "" {
		return nil, genjobs.MakeForbidden(errors.New("forbidden: the request has no identity"))
	}
	return next(ctx, info.RawPayload())
}

// WriteAccess lets in a request whose identity may change and run things,
// and names the operation for the audit (see auditCall), refused or not.
func (access) WriteAccess(ctx context.Context, info genjobs.WriteAccessInfo, next goa.Endpoint) (any, error) {
	call := auditCallFrom(ctx)
	if call != nil {
		call.action, call.target = operation(info.Method(), info.RawPayload())
	}
	id := IdentityFrom(ctx)
	if id.Role != store.RoleWrite {
		err := fmt.Errorf("forbidden: %s %q has the role %s, which only reads", id.Kind, id.Name, id.Role)
		if call != nil {
			call.refused, call.message = true, err.Error()
		}
		return nil, genjobs.MakeForbidden(err)
	}
	// Who it is, for what the method keeps of it (who acknowledged a failure).
	res, err := next(service.WithCaller(ctx, id.Kind+":"+id.Name), info.RawPayload())
	if err != nil && call != nil {
		call.status = errorStatus(err)
	}
	return res, err
}

// mcpWriteGate refuses, on tools/call, a tool that changes or runs
// something (one of actions) for an identity that only reads, before the
// MCP adapter decodes the arguments of the tool: WriteAccess runs only after
// they are decoded, so a call with arguments that are not good would end in
// an error of the tool, neither refused nor recorded. The tool is the name
// as Goa decoded it, which the adapter runs, so the two cannot disagree;
// WriteAccess still checks the call that runs. For an identity that may
// write, it marks the call as one of a tool that changes (auditCall.tool),
// so that one that ends before its method is told in the log.
func mcpWriteGate(next goa.Endpoint) goa.Endpoint {
	return func(ctx context.Context, req any) (any, error) {
		p, ok := req.(*mcpjobs.ToolsCallPayload)
		if !ok || !writeTools[p.Name] {
			return next(ctx, req)
		}
		call := auditCallFrom(ctx)
		if call != nil {
			call.tool = p.Name
		}
		id := IdentityFrom(ctx)
		if id.Role == store.RoleWrite {
			return next(ctx, req)
		}
		err := fmt.Errorf("forbidden: %s %q has the role %s, which only reads", id.Kind, id.Name, id.Role)
		if call != nil {
			call.action, call.target = p.Name, toolTarget(p.Name, p.Arguments)
			call.refused, call.message = true, err.Error()
		}
		return nil, goa.NewServiceError(err, "forbidden", false, false, false)
	}
}

// nameForm is the form of the names of jobs and groups (see the design).
var nameForm = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// writeTools are the MCP tools of the methods that WriteAccess lets in.
var writeTools = func() map[string]bool {
	m := map[string]bool{}
	for _, tool := range actions {
		m[tool] = true
	}
	return m
}()

// toolTarget is the target of a call of tool with the JSON arguments args,
// for the audit only: job:<name> or group:<name>, or jobs. The arguments are
// not checked yet, so a name not of the form of the names of jobs and groups
// is unknown: the record, which MCP clients read (list_audit), keeps no text
// that the client chose.
func toolTarget(tool string, args json.RawMessage) string {
	var a struct {
		Name string `json:"name"`
	}
	json.Unmarshal(args, &a)
	switch {
	case a.Name == "":
		return "jobs"
	case !nameForm.MatchString(a.Name):
		return "unknown"
	case strings.HasSuffix(tool, "_group"):
		return "group:" + a.Name
	}
	return "job:" + a.Name
}

// actions are the names of the operations of the methods that WriteAccess
// lets in (by their names in Go, as the interceptors are told them), in the
// words of their MCP tools, as the audit records them.
var actions = map[string]string{
	"Create": "create_job", "Update": "update_job", "Delete": "delete_job",
	"Pause": "pause_job", "Resume": "resume_job", "PauseJobs": "pause_jobs", "ResumeJobs": "resume_jobs",
	"Acknowledge": "acknowledge_job", "Unacknowledge": "unacknowledge_job",
	"Run": "run_job", "Rerun": "rerun_job", "DryRun": "dry_run_job", "ResetItems": "reset_items", "Cancel": "cancel_job",
	"CreateGroup": "create_group", "UpdateGroup": "update_group", "DeleteGroup": "delete_group",
}

// operation is the action and the target of a call of method with payload
// p: job:<name> or group:<name> by the name of the payload, or jobs for a
// call on many jobs.
func operation(method string, p any) (action, target string) {
	action = actions[method]
	if action == "" {
		action = method
	}
	name := payloadName(p)
	switch {
	case name == "":
		return action, "jobs"
	case strings.HasSuffix(method, "Group"):
		return action, "group:" + name
	}
	return action, "job:" + name
}

// payloadName is the field Name of the payload p (a pointer to a struct of
// the generated types), "" when it has none.
func payloadName(p any) string {
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return ""
	}
	f := v.Elem().FieldByName("Name")
	switch {
	case !f.IsValid():
		return ""
	case f.Kind() == reflect.String:
		return f.String()
	case f.Kind() == reflect.Pointer && !f.IsNil() && f.Elem().Kind() == reflect.String:
		return f.Elem().String()
	}
	return ""
}

// errorStatus is the HTTP status of an error of a method, as the design
// answers it on the REST API: the audit records it for the MCP tools too,
// whose errors come in a response of 200.
func errorStatus(err error) int {
	var se *goa.ServiceError
	if !errors.As(err, &se) || se.Fault {
		return http.StatusInternalServerError
	}
	switch se.Name {
	case "bad_request":
		return http.StatusBadRequest
	case "forbidden":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "conflict":
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// auditCall is what WriteAccess tells of a call of a method of the jobs
// service, for the audit and the response of the request (see audited): one
// for each request, in its context.
type auditCall struct {
	// action and target name the operation; action is "" when the request
	// called no method that changes or runs something.
	action, target string
	// status is the status of an error of the method; 0 to take the one
	// of the response.
	status int
	// refused is a call that the role of the identity may not make, with
	// the message of the refusal.
	refused bool
	message string
	// tool is the MCP tool of a call that changes or runs something (see
	// mcpWriteGate), "" for none.
	tool string
}

type auditCallKey struct{}

func withAuditCall(ctx context.Context, c *auditCall) context.Context {
	return context.WithValue(ctx, auditCallKey{}, c)
}

func auditCallFrom(ctx context.Context) *auditCall {
	c, _ := ctx.Value(auditCallKey{}).(*auditCall)
	return c
}
