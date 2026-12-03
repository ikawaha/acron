package design

import . "goa.design/goa/v3/dsl"

// WhoAmI is who a request is from, as the daemon took it.
var WhoAmI = Type("WhoAmI", func() {
	Description("Who the request is from, as the daemon took it")
	RequiredAttribute("kind", String, "How the request came: socket (the CLI on the machine of the daemon), session (a login of the dashboard), user (a person the load balancer or the OIDC provider logged in), key (an API key), oauth (a person through an OAuth token of acron), token (the token of the data directory)", func() {
		Example("user")
	})
	RequiredAttribute("name", String, "The name of the identity: the e-mail address of a person, the name of an API key, empty for a login of acron ui", func() {
		Example("alice@example.com")
	})
	RequiredAttribute("role", String, "read views only; write may change and run things too", func() {
		Enum("read", "write")
	})
	Attribute("session", Boolean, "A person logged in with a session of acron (the OIDC provider), who logs out at acron, not at the load balancer; left out otherwise")
})

// AuditEntry is one operation in the record of operations.
var AuditEntry = Type("AuditEntry", func() {
	Description("An operation that changed or ran something, or was refused")
	RequiredAttribute("id", Int64, "ID of the entry, for the next page (before)")
	RequiredAttribute("at", String, "When it was answered", timeDSL)
	RequiredAttribute("kind", String, "How the request came, as in whoami")
	RequiredAttribute("name", String, "Who sent it, as in whoami")
	RequiredAttribute("role", String, "The role of who sent it")
	RequiredAttribute("action", String, "What it did, in the words of the MCP tools (run_job, pause_job, create_key, ...)", func() {
		Example("run_job")
	})
	RequiredAttribute("target", String, "What it did it on: job:<name>, group:<name>, key:<name>, jobs for many", func() {
		Example("job:daily-report")
	})
	RequiredAttribute("status", Int, "The HTTP status it ended with: 403 for a refusal for lack of permission", func() {
		Example(200)
	})
})

var AuditList = Type("AuditList", func() {
	Description("Entries of the record of operations, the newest first")
	RequiredAttribute("entries", ArrayOf(AuditEntry))
})

// The daemon service is what the daemon itself tells, besides the jobs:
// who a request is from, and the record of operations. internal/server
// serves it, as both are its own (the identities of the requests, the
// audit), with the same access as the methods of the jobs service.
var _ = Service("daemon", func() {
	Description("The daemon itself: who a request is from, and the record of operations.")

	Error("forbidden", ErrorResult, "The request has no identity")
	HTTP(func() {
		Response("forbidden", StatusForbidden)
	})

	Method("whoami", func() {
		ServerInterceptor(ReadAccess)
		Description("Who the request is from, for the dashboard: its kind, name and role.")
		Result(WhoAmI)
		HTTP(func() {
			GET("/whoami")
		})
	})

	Method("audit", func() {
		ServerInterceptor(ReadAccess)
		Description("The record of operations, the newest first.")
		Payload(func() {
			Attribute("target", String, "Only the entries on this target, such as job:daily-report")
			Attribute("before", Int64, "Only the entries older than this ID, for the next page")
			Attribute("limit", Int, "Maximum number of entries: 50 when left out or not positive, at most 500")
		})
		Result(AuditList)
		Error("not_found", ErrorResult, "The daemon keeps no record of operations")
		HTTP(func() {
			GET("/audit")
			Param("target")
			Param("before")
			Param("limit")
			Response("not_found", StatusNotFound)
		})
	})
})
