// Package design defines the acron API with the Goa DSL.
//
//   - api.go: the API and its server
//   - jobs.go: the jobs service with its types and MCP tools
//   - dsl.go: shared attribute definitions
package design

import (
	. "goa.design/goa/v3/dsl"
)

var _ = API("acron", func() {
	Title("acron API")
	Description("Persistent cron jobs for AI agents: jobs run commands or claude prompts on a schedule, and survive the sessions that created them.")
	Version("0.1.0")
	Server("acron", func() {
		Services("jobs", "daemon", "local")
		Host("localhost", func() { URI("http://127.0.0.1:7319") })
	})
})
