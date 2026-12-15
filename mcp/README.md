# blaze-api/mcp

Building blocks for an [MCP](https://modelcontextprotocol.io) server in front
of a blaze-api service. An AI client (Claude, ChatGPT, Cursor, VS Code,
Codex, Gemini CLI, ...) connects to the MCP server; every tool call is
executed against the service's GraphQL API **with the caller's own
credential**, so the API's permissions, scopes and audit stay the single
source of truth.

```
module github.com/geniusrabbit/blaze-api/mcp
```

It is a nested module with its own `go.mod`: services that do not run an MCP
server do not pull in the MCP SDK. It depends on the official
[Go SDK](https://github.com/modelcontextprotocol/go-sdk) (protocol revision
2026-07-28 and older), [genqlient](https://github.com/Khan/genqlient)'s
client interface, zap and Prometheus. It does not import the root module, so
it also works against an API built on an older blaze-api, with fewer
features (see [Legacy fallback](#legacy-fallback)).

## Contents

- [How it works](#how-it-works)
- [Packages](#packages)
- [Talking to the API](#talking-to-the-api)
- [Authorization methods](#authorization-methods)
- [Connecting AI clients](#connecting-ai-clients)
- [Wiring a service](#wiring-a-service)
- [Writing tools](#writing-tools)
- [Operations](#operations)
- [Security invariants](#security-invariants)
- [Testing](#testing)

## How it works

The MCP server is a separate, **stateless** HTTP service. It keeps no
sessions and no tokens of its own; it can run any number of replicas behind
a plain load balancer.

```
AI client                    MCP server (this module)                 blaze-api service
─────────                    ────────────────────────                 ─────────────────
POST /mcp ──────────────▶  1 request id, panic recovery
Authorization: Bearer T    2 bearer check ─── cache miss ──▶ query currentCredential (Bearer T)
                             ◀── user, account, authorizer, scopes, expiry, audience ──┘
                           3 accept? (authorizer allowed, not expired,
                             audience == this server for OAuth tokens)
                           4 tools/list: only tools the scopes allow
                             tools/call: scope check, timeout, then
                             the tool handler ───────────────▶ GraphQL query/mutation (Bearer T)
                           5 upstream errors → stable tool error codes
◀─ JSON result ──────────  6 metrics + one log line per call
```

1. `mcphttp` assigns a request id (`X-Request-ID`, kept when the client
   sends a valid one) and recovers panics.
2. The SDK's bearer middleware calls the verifier. `mcpauth.BlazeVerifier`
   asks the API `currentCredential` **with the same token**. The answer is
   cached for a minute (invalid tokens for ten seconds), keyed by the
   SHA-256 of the token; the token itself is never stored or logged.
3. The verifier checks the authorizer, the expiry and, for OAuth tokens, the
   audience. A missing or rejected token answers `401` with a
   `WWW-Authenticate` challenge that points OAuth clients to the discovery
   document.
4. `mcpkit` hides the tools the credential's scopes do not allow and refuses
   calls to them with `permission_denied`. Write tools are not even
   registered when the server runs read-only.
5. The tool handler calls the API through `upstream.Client`. The caller's
   credential is already in the context; a handler never handles tokens.
6. Errors are mapped to a small, fixed set of codes. Upstream error texts are
   never shown to the model: they can contain internal details.

## Packages

| Package | What it does |
|---|---|
| `mcphttp` | The HTTP server: the MCP endpoint behind the bearer check, OAuth Protected Resource Metadata (RFC 9728), `/health`, `/healthcheck`, `/readiness`, request ids, panic recovery, graceful shutdown. `OpsHandler` serves `/metrics` and pprof on a separate, internal port. |
| `mcpkit` | The MCP server: `NewServer`, `AddTool[In, Out]` with `Read`/`Write` access, scope filtering of `tools/list`, per-call timeout, stable error codes, metrics (`mcp_tool_calls_total`, `mcp_tool_call_duration_seconds`), paging helpers (`PageInput`, `FitRows`). |
| `mcpauth` | Who the caller is: `Principal`, the `Verifier` interface, `BlazeVerifier` (asks the API), `Cache`, `Chain`, and `TokenVerifier` to plug any verifier into the SDK. |
| `upstream` | The GraphQL client of the API: implements genqlient's `graphql.Client`, forwards the caller's credential, request id and user agent, limits the response size, and classifies errors into `Kind`s. `Credential` is a redacting wrapper: printing it shows `[redacted]`. |
| `requestctx` | The request id in the context. |
| `mcptest` | Test harness: a fake blaze-api (`Upstream`) with credentials and operation handlers, a full server on `httptest`, and an MCP client session (`Connect`). |
| `example` | A runnable server with one read and one write tool. Start here. |

## Talking to the API

All traffic to the API is plain GraphQL over HTTP POST to the service's
`/graphql` endpoint (`upstream.Options.Endpoint`).

- **Credential.** The `Authorization: Bearer <token>` the client sent is
  forwarded unchanged (API keys and OAuth tokens alike). The API applies its
  usual authorizers, permissions and scopes. `BlazeVerifierOptions.Exchange`
  is the hook for deployments that must swap the token first (for example
  RFC 8693 token exchange); by default the token is passed through.
- **Generated or hand-written queries.** `upstream.Client` implements
  `graphql.Client`, so genqlient-generated functions work as is. For small
  cases `client.Query(ctx, "OperationName", query, variables, &out)` is
  enough.
- **Headers.** `User-Agent` (from `Options.UserAgent`) and `X-Request-ID`
  are sent on every call, so API logs and MCP logs join on the request id.
- **Limits.** 30 s timeout per HTTP call, 4 MiB response limit, no
  redirects, no proxy from the environment. All configurable in
  `upstream.Options`.
- **Identity query.** The verifier sends:

  ```graphql
  query MCPVerifyCredential {
    currentCredential {
      userID accountID authorizer scopes expiresAt audience
    }
  }
  ```

  `currentCredential` is served by the root module
  (`repository/account/delivery/graphql/account_credential`). It needs no
  permission and answers `UNAUTHENTICATED` for anonymous sessions.

### Error codes

The API marks its errors with `extensions.code` (root module:
`directives.ErrorPresenter` and the directives). The client maps them:

| API answer | `upstream.Kind` | Tool error code seen by the model |
|---|---|---|
| HTTP 401, `UNAUTHENTICATED` | `unauthenticated` | `unauthenticated` (and the token is evicted from the cache) |
| `FORBIDDEN`, `API_KEY_SCOPE` | `permission_denied` | `permission_denied` |
| `NOT_FOUND` | `not_found` | `not_found` |
| `BAD_USER_INPUT`, HTTP 422 validation errors | `invalid_argument` | `invalid_argument` |
| HTTP 5xx, timeouts, network errors, unknown errors | `upstream_unavailable` | `upstream_unavailable`; for a write tool `write_outcome_unknown` |

A tool result that failed is `isError: true` with the text
`error_code=<code>\n<fixed message>`. A handler can return its own message
with `mcpkit.Errorf(code, ...)` or `mcpkit.InvalidArgument(...)`.

APIs that do not set codes yet are still understood through a fallback on
the known message texts ("authorization required", "access forbidden", ...).

### Legacy fallback

An API built on a blaze-api without `currentCredential` answers the identity
query with `GRAPHQL_VALIDATION_FAILED`. With
`BlazeVerifierOptions.LegacyFallback` the verifier then asks
`currentUser { userID }`, `currentAccount { accountID }` and, best effort,
`currentSession { scopes }`. That is enough for API keys, but the authorizer,
expiry and audience are unknown, so **OAuth tokens cannot be accepted in
this mode**. Turn it off once the API serves `currentCredential`.

## Authorization methods

The server accepts a bearer token in the `Authorization` header and nothing
else: tokens in the query string are refused by design (they leak into logs
and browser history). Which tokens are valid is decided by the API.

| Method | Authorizer code | Use it for | Notes |
|---|---|---|---|
| **API key** (direct access token) | `directtoken` | IDEs and CLIs (Claude Code, Cursor, VS Code, Codex, Gemini CLI, Windsurf), agents built on the Claude or OpenAI API, scripts | Created in the control panel. Scopes limit it (`read`, `write`, or `nil` = everything the user may do). Expiry is honoured. |
| **OAuth 2.1 access token** | `oauth2` | Hosted assistants that only speak OAuth: claude.ai, Claude Desktop and mobile connectors, ChatGPT; also optional for every IDE above | The token's audience must contain this server's `Resource` URL (RFC 8707), so a token issued for another resource is refused. Issued by the API's authorization server (`pkg/auth/oauth2/authserver`, below). |
| **Login token** (JWT session) | `jwt` | Your own front-end calling the MCP server | Exclude it with `AllowedAuthorizers` when the MCP server is only for AI clients. |
| **Dev token** | `devtoken` | Local development only | The API accepts it only in dev mode. |

`BlazeVerifierOptions.AllowedAuthorizers` restricts which of these the MCP
server takes. Nil (the default) accepts every kind the API accepts; a
production server usually sets
`[]string{mcpauth.AuthorizerAPIKey, mcpauth.AuthorizerOAuth2}`.

### Scopes

Tools are registered as `mcpkit.Read` or `mcpkit.Write` and need the `read`
or `write` scope. A credential without scopes (an unrestricted key, a login
token) may call everything the user's permissions allow; the API still
checks those permissions on every query. `MCP_READ_ONLY`-style deployments
(`mcpkit.Options.ReadOnly`) do not register write tools at all.

### OAuth discovery

When `mcphttp.Options.AuthorizationServers` is set, the server is an OAuth
2.1 protected resource as the MCP authorization spec requires:

- `401` answers carry
  `WWW-Authenticate: Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`.
- Protected Resource Metadata (RFC 9728) is served at both
  `/.well-known/oauth-protected-resource/mcp` and
  `/.well-known/oauth-protected-resource`, with `resource`,
  `authorization_servers`, `scopes_supported` and
  `bearer_methods_supported: ["header"]`.
- `Resource` must be the public URL of the MCP endpoint
  (`https://mcp.example.com/mcp`); clients send it as the `resource`
  parameter and the API puts it in the token's audience.

The **authorization server** is the blaze-api service itself:
`pkg/auth/oauth2/authserver` in the root module serves it on top of the
service's fosite provider. Endpoints (prefix `/oauth` by default):

| Endpoint | What it does |
|---|---|
| `GET /.well-known/oauth-authorization-server` | Metadata (RFC 8414): S256 only, `none` and secret auth methods, `client_id_metadata_document_supported`, `registration_endpoint`, `authorization_response_iss_parameter_supported` |
| `GET /oauth/authorize` | Validates the request (client, redirect URI, PKCE S256, `resource`) and redirects the browser to the service's consent page |
| `GET /oauth/authorize/request?request=…` | What the consent page shows: client name, scopes, resource |
| `POST /oauth/authorize/decision` | The signed-in user approves or denies; answers where to send the browser |
| `POST /oauth/token` | Authorization code and refresh token grants (form-encoded); refresh tokens rotate, a reused one gets `invalid_grant` |
| `POST /oauth/revoke` | Token revocation (RFC 7009) |
| `POST /oauth/register` | Dynamic client registration (RFC 7591) |

What each client needs, and how it is covered:

| Requirement | Who needs it | Covered by |
|---|---|---|
| Metadata with `code_challenge_methods_supported: ["S256"]` | all OAuth clients | metadata endpoint |
| Authorization code + PKCE S256, public clients | all | `/authorize`, `/token`; `plain` and missing PKCE are refused |
| `resource` parameter (RFC 8707) → token audience | all; the MCP server checks it | must be one of `Resources`; with one resource it is the default |
| Client ID Metadata Documents | Claude, ChatGPT, VS Code | `client_id` that is an https URL is fetched (SSRF-safe, cached) |
| Dynamic Client Registration | Cursor, Codex, Gemini CLI, `mcp-remote`, Claude as fallback | `/register` |
| Loopback redirects on any port | Claude Code, Codex, Gemini CLI, VS Code, Cursor | `127.0.0.1`, `[::1]` and `localhost` |
| Refresh token rotation, `invalid_grant` | Claude, ChatGPT | fosite + storage |
| `iss` in the authorization response (RFC 9207) | recommended by the spec | added to every redirect |

Tokens are bound to the user **and account** that approved the request
(`auth_session.user_id`, `account_id`, migration
`015_auth_session_user_account`), so one client such as Claude serves every
user. The granted `read`/`write` scopes limit the token in the API exactly
like an API key's scopes, and `offline_access` is granted to clients that
may refresh, so they get a refresh token.

Redirect URIs of the hosted assistants, for reference:

- Claude (claude.ai, Desktop, mobile): `https://claude.ai/api/mcp/auth_callback`
- ChatGPT: `https://chatgpt.com/connector_platform_oauth_redirect`

### The consent page

The service's front-end owns the sign-in and consent UI (`ConsentURL`):

1. `/oauth/authorize` redirects the browser to
   `ConsentURL?request=<signed request>`. The request is signed and valid
   for ten minutes; the server keeps no state.
2. The page signs the user in as usual, then calls
   `GET /oauth/authorize/request?request=…` and shows the client name,
   scopes and resource.
3. On Allow or Deny it calls `POST /oauth/authorize/decision` with the
   user's login token (`Authorization: Bearer <JWT>`) and
   `{"request": "…", "approve": true}`. Only login sessions may decide
   (`ApproveAuthorizers`, default `jwt`): an API key or an OAuth token
   cannot approve another client. The account is the session's current
   account.
4. The answer is `{"redirect_to": "…"}`; the page sets
   `window.location` to it, which returns the user to the AI client.

## Connecting AI clients

In the examples the server runs at `https://mcp.example.com/mcp` and the API
key is in the environment variable `EXAMPLE_API_KEY`. The transport is
**Streamable HTTP** (one URL, `POST`); every current client speaks it. The
server answers in JSON and keeps no session, so reconnects and load
balancing need nothing special.

| Client | API key | OAuth |
|---|---|---|
| Claude Code | yes | yes |
| Claude (claude.ai, Desktop, mobile) | via `mcp-remote` in Desktop only | yes (custom connector) |
| ChatGPT (connectors, developer mode) | no | yes |
| Cursor | yes | yes |
| VS Code (GitHub Copilot) | yes | yes |
| Codex CLI | yes | yes |
| Gemini CLI | yes | yes |
| Windsurf | yes | yes |
| Claude API (MCP connector) | yes | token obtained by your app |
| OpenAI Responses API (`mcp` tool) | yes | token obtained by your app |
| Clients that only run local (stdio) servers | via `mcp-remote` | via `mcp-remote` |

### Claude Code

```sh
# API key
claude mcp add --transport http example https://mcp.example.com/mcp \
  --header "Authorization: Bearer $EXAMPLE_API_KEY"

# OAuth: add without a header, then run /mcp in Claude Code and sign in
claude mcp add --transport http example https://mcp.example.com/mcp
```

Or in a project's `.mcp.json` (environment variables are expanded):

```json
{
  "mcpServers": {
    "example": {
      "type": "http",
      "url": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer ${EXAMPLE_API_KEY}" }
    }
  }
}
```

### Claude (claude.ai, Desktop, mobile)

Settings → Connectors → **Add custom connector**, URL
`https://mcp.example.com/mcp`. Claude discovers the authorization server and
opens the sign-in page; the connector then syncs to Desktop and mobile.
Hosted Claude connects from Anthropic's cloud, so the server must be
reachable from the internet.

For an API key in Claude Desktop, run the server through the `mcp-remote`
bridge in `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "example": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "https://mcp.example.com/mcp",
               "--header", "Authorization:${EXAMPLE_AUTH}"],
      "env": { "EXAMPLE_AUTH": "Bearer <api key>" }
    }
  }
}
```

### ChatGPT

Settings → Apps & Connectors → enable developer mode → **Create**, URL
`https://mcp.example.com/mcp`, authentication **OAuth**. ChatGPT does not
send custom API keys; it signs in through the OAuth authorization server.

### Cursor

`~/.cursor/mcp.json` or the project's `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "example": {
      "url": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer <api key>" }
    }
  }
}
```

Leave `headers` out to sign in with OAuth.

### VS Code

`.vscode/mcp.json`; VS Code asks for the key once and stores it securely:

```json
{
  "inputs": [
    { "type": "promptString", "id": "example-key", "description": "Example API key", "password": true }
  ],
  "servers": {
    "example": {
      "type": "http",
      "url": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer ${input:example-key}" }
    }
  }
}
```

Without `headers` VS Code starts the OAuth sign-in.

### Codex CLI

`~/.codex/config.toml`:

```toml
[mcp_servers.example]
url = "https://mcp.example.com/mcp"
bearer_token_env_var = "EXAMPLE_API_KEY"
```

For OAuth leave out `bearer_token_env_var` and run
`codex mcp login example`.

### Gemini CLI

```sh
gemini mcp add --transport http \
  --header "Authorization: Bearer $EXAMPLE_API_KEY" \
  example https://mcp.example.com/mcp
```

or in `settings.json` (note `httpUrl`, not `url`):

```json
{
  "mcpServers": {
    "example": {
      "httpUrl": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer $EXAMPLE_API_KEY" }
    }
  }
}
```

Without `headers` Gemini CLI discovers OAuth on the first `401`.

### Windsurf

`~/.codeium/windsurf/mcp_config.json`:

```json
{
  "mcpServers": {
    "example": {
      "serverUrl": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer ${env:EXAMPLE_API_KEY}" }
    }
  }
}
```

### Agents on the Claude API or the OpenAI API

Both APIs call the MCP server from the provider's cloud with a token your
application supplies:

```jsonc
// Claude Messages API, MCP connector
"mcp_servers": [{
  "type": "url",
  "url": "https://mcp.example.com/mcp",
  "name": "example",
  "authorization_token": "<api key>"
}]

// OpenAI Responses API
"tools": [{
  "type": "mcp",
  "server_label": "example",
  "server_url": "https://mcp.example.com/mcp",
  "headers": { "Authorization": "Bearer <api key>" }
}]
```

Check the providers' documentation for the current beta flags.

### Clients without remote servers

Any client that can only start local processes can use the
[`mcp-remote`](https://www.npmjs.com/package/mcp-remote) bridge as shown for
Claude Desktop above. Without `--header` it runs the OAuth flow itself.

## Wiring a service

### 1. The API (root module)

```yaml
# gqlgen.yml: serve currentCredential
schema:
  - <blaze-api>/repository/account/delivery/graphql/account_credential/*.graphql
```

```go
// the generated resolver
func (r *queryResolver) CurrentCredential(ctx context.Context) (*models.CurrentCredential, error) {
	return account_credential.CurrentCredential(ctx)
}

// stable error codes in extensions.code
srv.SetErrorPresenter(directives.ErrorPresenter)

// API keys on /graphql only, not on the login or OAuth endpoints
auth.OnlyPaths(accountauth.NewDirectTokenAuthorizer(loader, tokens), "/graphql")
```

The OAuth and JWT authorizers already record the expiry and audience that
`currentCredential` reports.

For OAuth (claude.ai, ChatGPT and the OAuth flow of every other client),
serve the authorization server from the API and build the consent page in
the front-end (see [The consent page](#the-consent-page)):

```go
authServer, err := authserver.New(authserver.Options{
	Issuer:     "https://api.example.com",
	Provider:   oauth2provider, // serverprovider.NewProvider, EnforcePKCEForPublicClients on
	Storage:    oauth2storage,  // serverprovider.NewDatabaseStorage
	ConsentURL: "https://app.example.com/oauth/consent",
	Secret:     requestSigningKey, // 32+ bytes
	Resources:  []string{"https://mcp.example.com/mcp"},
})
handler := authServer.Handler()
for _, path := range authServer.Paths() {
	mux.Handle(path, handler) // behind the auth middleware
}
```

The example API does this when `OAUTH2_ISSUER`, `OAUTH2_CONSENT_URL` and
`OAUTH2_RESOURCES` are set. Rate limit `/oauth/register` at the edge:
registration is open, as MCP clients expect.

### 2. The MCP server

The full program is in [`example/main.go`](example/main.go). In short:

```go
cache := mcpauth.NewCache(mcpauth.CacheOptions{})
client, err := upstream.New(upstream.Options{
	Endpoint:          "https://api.example.com/graphql",
	UserAgent:         "example-mcp/1.0",
	OnUnauthenticated: cache.Evict, // a revoked token stops working at once
})
verifier, err := mcpauth.NewBlazeVerifier(mcpauth.BlazeVerifierOptions{
	Client:   client,
	Cache:    cache,
	Resource: "https://mcp.example.com/mcp",
	Logger:   logger,
})
server := mcpkit.NewServer(mcpkit.Options{Name: "example", Version: "1.0.0", Logger: logger, Registerer: registry})
// ... mcpkit.AddTool(server, ...)
httpServer, err := mcphttp.New(mcphttp.Options{
	Listen:               ":8080",
	MCP:                  server.Handler(),
	Verifier:             mcpauth.TokenVerifier(verifier),
	Resource:             "https://mcp.example.com/mcp",
	AuthorizationServers: []string{"https://api.example.com"}, // empty = API keys only
	ToolTimeout:          server.ToolTimeout(),
	Logger:               logger,
})
return httpServer.Run(ctx)
```

```sh
API_GRAPHQL_URL=http://localhost:8581/graphql go run ./example
```

| Example variable | Meaning |
|---|---|
| `API_GRAPHQL_URL` | The API's GraphQL endpoint |
| `MCP_RESOURCE` | Public URL of the MCP endpoint; required with OAuth |
| `MCP_AUTHORIZATION_SERVER` | Issuer URL of the API's OAuth server; empty = API keys only |
| `MCP_READ_ONLY` | `true` skips write tools |
| `MCP_LISTEN` | Listen address, default `:8080` |

## Writing tools

```go
type FindInput struct {
	Query string `json:"query" jsonschema:"text to search for"`
	mcpkit.PageInput
}

mcpkit.AddTool(server, &mcp.Tool{
	Name:        "example_find_items",
	Description: "Find items by name. Returns at most page_size rows.",
}, mcpkit.Read, func(ctx context.Context, call mcpkit.Call, input FindInput) (FindOutput, error) {
	if strings.TrimSpace(input.Query) == "" {
		return FindOutput{}, mcpkit.InvalidArgument("query must not be empty.")
	}
	page, err := input.Resolve(20, 100)
	if err != nil {
		return FindOutput{}, err
	}
	response, err := generated.FindItems(ctx, client, input.Query, page.Offset(), page.Size)
	if err != nil {
		return FindOutput{}, err // mapped to a stable code
	}
	return toOutput(response), nil
})
```

- Prefix tool names with the service name; models see tools of many
  servers side by side.
- `call.Principal` holds the user, account and scopes when a tool needs
  them; the credential is never exposed to handler code.
- Return plain errors from the client: `mcpkit` maps them. Return
  `mcpkit.Errorf` only for a message written for the model.
- Keep results small: `mcpkit.FitRows` trims a slice to a byte budget.

## Operations

- `/health` and `/healthcheck`: liveness. `/readiness`: calls
  `mcphttp.Options.Readiness` when set (for example a cheap API query).
- `mcphttp.OpsHandler(registry)` serves `/metrics` and `/debug/pprof/`;
  bind it to an internal port only.
- Metrics: `mcp_tool_calls_total{tool, outcome}`,
  `mcp_tool_call_duration_seconds{tool}`, verifier and upstream observers
  through `Observe` callbacks.
- Shutdown drains in-flight calls for the tool timeout plus 15 seconds.

## Security invariants

- The MCP server never mints, stores or logs credentials. Cache keys are
  SHA-256 fingerprints; `Credential` and `Principal` print as `[redacted]`.
- Tokens are read from the `Authorization` header only, and the header is
  removed before tool code runs.
- OAuth tokens are accepted only when their audience is this server
  (`Resource`), so a token issued to another client or API cannot be
  replayed here, and this server's tokens are not forwarded to other
  resources.
- Every tool call runs with the caller's credential; the API's permission
  checks apply to the AI exactly as to the user.
- Errors shown to the model use fixed texts; upstream messages, URLs and
  stack traces stay in the logs.
- Verification failures caused by an API outage answer `500`, not `401`,
  so clients do not discard valid tokens and restart the sign-in.
- Requests are limited (1 MiB body, 4 KiB token, 4 MiB upstream answer)
  and timed out (5 s verification, 60 s tool call by default).
- Cross-origin browser requests are refused (`http.CrossOriginProtection`),
  which blocks DNS rebinding and CSRF against local deployments.

## Testing

`mcptest` runs the real server against a fake API:

```go
harness := mcptest.New(t, func(client *upstream.Client) *mcpkit.Server {
	return NewServer(client, mcpkit.Options{Name: "example", Version: "test"})
})
harness.Upstream.AddCredential("key-1", mcptest.Credential{UserID: 1, AccountID: 2, Scopes: []string{"read"}})
harness.Upstream.Handle("FindItems", func(call mcptest.UpstreamCall) mcptest.UpstreamAnswer {
	return mcptest.UpstreamAnswer{Data: map[string]any{"items": []any{}}}
})
session := harness.Connect(t, "key-1")
result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "example_find_items", Arguments: map[string]any{"query": "a"}})
```

```sh
cd mcp && go test -race ./...   # or: make test-mcp
```
