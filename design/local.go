package design

import . "goa.design/goa/v3/dsl"

// LocalAccess lets in only the requests on the socket of the data directory,
// whose peer is the user of the daemon: internal/server serves the local
// service on the socket only, and LocalAccess refuses any other identity
// should it be served elsewhere. It also names the operations that change
// something for the record of operations.
var LocalAccess = Interceptor("LocalAccess", func() {
	Description("Lets in a request on the socket only, and names the operation for the audit")
})

var LoginCode = Type("LoginCode", func() {
	Description("A code that logs a browser in to the dashboard, once")
	RequiredAttribute("code", String, "The code, for /login?code=")
	RequiredAttribute("expires_in", Int, "Seconds the code is good for")
	RequiredAttribute("url", String, "The URL of the dashboard", func() { Example("http://127.0.0.1:7319") })
})

var EndedSessions = Type("EndedSessions", func() {
	Description("How many logins of the dashboard ended")
	RequiredAttribute("deleted", Int, "Number of the logins ended")
})

var APIKeyInfo = Type("APIKeyInfo", func() {
	Description("An API key, without its value")
	RequiredAttribute("name", String, "Name of the key")
	RequiredAttribute("role", String, "read or write", func() { Enum("read", "write") })
	RequiredAttribute("created_at", String, "When it was made", timeDSL)
	Attribute("last_used_at", String, "When it was last used, to the minute; left out for never", timeDSL)
})

var APIKeyList = Type("APIKeyList", func() {
	RequiredAttribute("keys", ArrayOf(APIKeyInfo))
})

var NewAPIKey = Type("NewAPIKey", func() {
	Description("A key just made, with its value, which is shown only now")
	RequiredAttribute("name", String, "Name of the key")
	RequiredAttribute("role", String, "read or write")
	RequiredAttribute("key", String, "The value of the key, for Authorization: Bearer")
})

var OAuthFamily = Type("OAuthFamily", func() {
	Description("An authorization of a client for a person: the tokens of one grant and its refreshes")
	RequiredAttribute("family", String, "ID of the family, for oauth rm")
	RequiredAttribute("email", String, "The person")
	RequiredAttribute("client_id", String, "The client")
	RequiredAttribute("client_name", String, "The name the client gave, empty for none")
	RequiredAttribute("scope", String, "acron:read or acron:write")
	RequiredAttribute("resource", String, "What the tokens are for: the MCP or the REST API")
	RequiredAttribute("refreshed_at", String, "When it was last refreshed", timeDSL)
	RequiredAttribute("expires_at", String, "When its refresh token expires", timeDSL)
})

var OAuthFamilyList = Type("OAuthFamilyList", func() {
	RequiredAttribute("families", ArrayOf(OAuthFamily))
})

var RevokedOAuth = Type("RevokedOAuth", func() {
	RequiredAttribute("families", Int, "Number of the families taken back")
})

// The local service is what only the user of the daemon may do, on its
// machine: the socket of the data directory serves it, never the TCP
// address. It is no MCP tool (the MCP relay on the socket would let Claude
// make keys) and not in the OpenAPI description of the API of the server.
var _ = Service("local", func() {
	Description("What only the user of the daemon may do, over the socket of the data directory: logins of the dashboard, API keys, authorizations of OAuth, and stopping the daemon.")
	Meta("openapi:generate", "false")
	ServerInterceptor(LocalAccess)

	Error("forbidden", ErrorResult, "The request did not come on the socket")
	Error("not_found", ErrorResult, "No such thing, or the daemon does not keep it")
	HTTP(func() {
		Response("forbidden", StatusForbidden)
		Response("not_found", StatusNotFound)
	})

	Method("login_code", func() {
		Description("Give a code that logs a browser in to the dashboard once, within a minute (acron ui).")
		Result(LoginCode)
		HTTP(func() {
			POST("/local/login-code")
		})
	})

	Method("end_sessions", func() {
		Description("End the logins of the dashboard in every browser (acron ui -logout).")
		Result(EndedSessions)
		HTTP(func() {
			DELETE("/local/sessions")
		})
	})

	Method("list_keys", func() {
		Description("List the API keys, without their values.")
		Result(APIKeyList)
		HTTP(func() {
			GET("/local/keys")
		})
	})

	Method("create_key", func() {
		Description("Make an API key and give its value, once.")
		Payload(func() {
			RequiredAttribute("name", String, "Name of the key: lowercase letters, digits, _, . and -, not default", func() {
				Pattern(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
				Example("monitor")
			})
			RequiredAttribute("role", String, "read sees; write also changes and runs", func() {
				Enum("read", "write")
			})
		})
		Result(NewAPIKey)
		Error("bad_request", ErrorResult, "The name is default")
		Error("conflict", ErrorResult, "A key has the name")
		HTTP(func() {
			POST("/local/keys")
			Response(StatusCreated)
			Response("bad_request", StatusBadRequest)
			Response("conflict", StatusConflict)
		})
	})

	Method("delete_key", func() {
		Description("Remove an API key: it is refused from the next request.")
		Payload(func() {
			RequiredAttribute("name", String, "Name of the key")
		})
		HTTP(func() {
			DELETE("/local/keys/{name}")
			Response(StatusNoContent)
		})
	})

	Method("list_oauth", func() {
		Description("List the authorizations of the clients of OAuth (families of tokens) not expired.")
		Result(OAuthFamilyList)
		HTTP(func() {
			GET("/local/oauth")
		})
	})

	Method("revoke_oauth", func() {
		Description("Take back the authorizations matching all of the person, the client and the family given (one at least); by a person or a client, their consents and the codes not exchanged too.")
		Payload(func() {
			Attribute("email", String, "The person")
			Attribute("client", String, "The client ID")
			Attribute("family", String, "The family")
		})
		Result(RevokedOAuth)
		Error("bad_request", ErrorResult, "None of email, client and family is given")
		HTTP(func() {
			DELETE("/local/oauth")
			Param("email")
			Param("client")
			Param("family")
			Response("bad_request", StatusBadRequest)
		})
	})

	Method("prepare_stop", func() {
		Description("Tell the daemon what to do, when it stops within the next two minutes, with the runs going on under their supervisors: keep them, for the next daemon to take back (acron restart, acron stop -keep), or stop them (acron stop, acron uninstall). Without it, a stop keeps them.")
		Payload(func() {
			Attribute("keep_runs", Boolean, "Keep the runs going on under their supervisors", func() { Default(false) })
		})
		HTTP(func() {
			POST("/local/prepare-stop")
			Response(StatusNoContent)
		})
	})

	Method("shutdown", func() {
		Description("Stop the daemon, as a signal does (acron stop on Windows, whose service manager kills the process).")
		HTTP(func() {
			POST("/local/shutdown")
			Response(StatusAccepted)
		})
	})
})
