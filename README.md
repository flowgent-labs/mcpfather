# MCPFather

[![Build & Test](https://github.com/flowgent-labs/mcpfather/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/flowgent-labs/mcpfather/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/go-1.26.4-00ADD8?logo=go)](https://go.dev/dl/)
[![License](https://img.shields.io/badge/license-AGPL--3.0--or--later-blue)](./LICENSE)
[![OpenAPI](https://img.shields.io/badge/spec-OpenAPI%202%20%7C%203-6C8EBF)](https://www.openapis.org/)
[![MCP](https://img.shields.io/badge/protocol-MCP-blue)](https://modelcontextprotocol.io/)
[![OIDC](https://img.shields.io/badge/auth-OIDC-CB3837?logo=openid)](https://openid.net/connect/)
[![Prometheus](https://img.shields.io/badge/metrics-Prometheus-E6522C?logo=prometheus)](https://prometheus.io/)
[![OpenTelemetry](https://img.shields.io/badge/tracing-OTel-5C4EE5?logo=opentelemetry)](https://opentelemetry.io/)
[![Helm](https://img.shields.io/badge/deploy-Helm-0F1689?logo=helm)](https://helm.sh/)

*An Enhanced enterprise-grade MCP generator / builder — generates production-ready MCP servers from OpenAPI specs, Each API operation becomes an AI-callable tool with typed schemas and customized aggregate virtual tools(Reduce tokens consumption), auth forwarding, and helm chart deployment and OTEL observability, and even use as regular CLI in development.*

## Features

- **OAS 2.x / 3.x support** — JSON or YAML, one-command generation. Every OpenAPI operation becomes a typed MCP tool with structured input/output schemas.
- **Virtual Tools** — Declaratively compose native tools into pipelines (e.g `call → jq → foreach → emit → return`). Drastically reduces LLM token consumption for multi-step API workflows.
- **Enterprise Auth** — Frontend OIDC JWT bearer validation (RFC 9728 Resource Server), backend OAuth client credentials, and static web/cookie tokens for upstream APIs. Frontend and backend credentials are fully decoupled per the MCP Token Passthrough Prohibition.
- **Prometheus Metrics** — Standard `mcp_tool_call_duration_seconds` histogram exported for every native and virtual tool invocation, with configurable boundaries and static labels.
- **OTel Distributed Tracing** — Optional OpenTelemetry tracing via OTLP gRPC (`-tags otel`). W3C trace context is propagated to upstream APIs for end-to-end visibility across agent teams.
- **Deployment Artifacts** — Generated projects ship with Dockerfile, Helm chart, Makefile targets, and K8s manifests (ConfigMap, Secret, HPA, Ingress/Gateway, SecretProviderClass for GCP).
- **TFS Data Plane Server** — Built-in REST endpoints (`/_/tfs/*`) for binary file upload and download, cleanly separated from the JSON-RPC 2.0 control plane at `/mcp`. OpenAPI file transfer operations become MCP tools that route binary payloads through the data plane, not the control channel.

## Generated MCP Server Architecture

![MCPFather generated server capabilities](docs/architecture/assets/mcpfather-server-capabilities.svg)

OpenCode, Codex and Claude Code discover **native tools** and **virtual tools** from the same generated server. A native handler maps one OpenAPI operation to its business HTTP request. A virtual tool runs a YAML pipeline that can call native tools, make named HTTP requests, reshape JSON with jq, run item pipelines with `foreach` and `emit`, and execute local or Relay commands. TFS delivers temporary files alongside MCP tool results.

[Architecture whitepaper](docs/architecture/Virtual-Tools-Whitepaper.md) · [中文架构白皮书](docs/architecture/Virtual-Tools-Whitepaper_ZH.md) · [Relay sequence diagram](docs/architecture/assets/mcpfather-command-relay-flow.svg) · [Use-case verifiers](use-cases/verifiers/README.md)

## Quick Start

### Build Generator

```sh
make
```

### Generate MCP server (e.g: Confluence)

```sh
./bin/mcpfather -v \
    -i use-cases/swaggers/confluence-server-v10.2.14.oas.v3.0.1.json \
    -o use-cases/confluence-mcp \
    --includes "listSpaces,createPage,updatePage,deletePage"
```

### Start in `HTTP` mode (example)

- The server defaults to httpbin.org which echoes requests — great for quick verification:

```sh
export MCP__UPSTREAM__DEFAULT__ENDPOINT=https://api.example.com

# Optional 1: setup token from env
export MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN=your-token
use-cases/confluence-mcp/bin/confluence-mcp -v 10 --transport http --port 8080

# Optional 2: setup token from file (e.g: echo -n "YOUR_TOKEN" > /path/to/.credentials)
export MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE=/path/to/.credentials
use-cases/confluence-mcp/bin/confluence-mcp -v 10 --transport http --port 8080
```

- Test with `mcpclient.sh` (for `HTTP` transport only)

```sh
./mcpclient.sh list-tools
./mcpclient.sh call GetPage '{"id": "123456"}'
```

- Inspection MCP frontend authentication (OAuth2.1).

```bash
# Start the MCP server with HTTP mode.
export MCP__SERVER__AUTH__OIDC__ENABLED=true
export MCP__SERVER__AUTH__OIDC__DISCOVERY_URL="https://keycloak.example.com/realms/master/.well-known/openid-configuration"
export MCP__SERVER__AUTH__OIDC__AUDIENCE="confluence-mcp"
./bin/confluence-mcp -v 10 --transport http --port 8080

# Obtain the OAuth2.1 metadata.
curl -s https://iam.example.com/realms/master/.well-known/openid-configuration

curl -s localhost:8080/.well-known/oauth-protected-resource
#{"resource":"confluence-mcp","authorization_servers":["https://keycloak.example.com/realms/master"],"bearer_methods_supported":["header"]}
```

### Run in `CLI` Mode (example)

Invoke tools directly from the command line — no MCP agent needed. Useful for debugging, scripting, and manual API exploration. The CLI reuses the same `mcptools` handlers as the MCP server, so every call makes a real HTTP request upstream.

```sh
# Set your upstream endpoint (required for real API calls)
export MCP__UPSTREAM__DEFAULT__ENDPOINT=https://api.example.com
export MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN=your-token

# First call: list available tools
use-cases/confluence-mcp/bin/confluence-mcp -t cli list

# First tool call: fetch a page by ID
use-cases/confluence-mcp/bin/confluence-mcp -t cli Getpage --id 123456

# Show tool-specific help (GNU-style usage)
use-cases/confluence-mcp/bin/confluence-mcp -t cli Getpage --help

# Call a tool with GNU-style --flag arguments
use-cases/confluence-mcp/bin/confluence-mcp -t cli ListSpaces --limit=5 --type global
use-cases/confluence-mcp/bin/confluence-mcp -t cli SearchContent --cql 'type=page AND text~"API"' --limit 10

# Call a tool without arguments (for tools that have no required params)
use-cases/confluence-mcp/bin/confluence-mcp -t cli ListSpaces
```

## Generator Self Configuration

```sh
./bin/mcpfather -i spec.yaml -o output-dir [--includes op1,op2] [--excludes op3] [-v]
```

| Flag | Description | Example |
|---|---|---|
| `-i, --input` | Path to the OpenAPI specification file (JSON or YAML) | `spec.yaml` |
| `-o, --output` | Path to the output MCP server directory | `./my-mcp` |
| `--includes` | Comma-separated `operationId` values to generate (omit for all) | `listSpaces,createPage` |
| `--excludes` | Comma-separated `operationId` values to skip | `healthCheck,status` |
| `-v, --verbose` | Print step-by-step generation details | |
| `--validation` | Enable OpenAPI schema validation | |

Values are matched against the `operationId` field in the OpenAPI spec (exact string match). An `operationId` appearing in both `--includes` and `--excludes` triggers an error.

### Filtering

Use `--includes` and `--excludes` to control which operations generate MCP tools. Values are the `operationId` strings from your OpenAPI spec.

- for example - Generate the Atlassian Confluence MCP server

```sh
# Only generate tools for specific operations
./bin/mcpfather -i use-cases/swaggers/confluence-server-v10.2.14.oas.v3.0.1.json \
    -o use-cases/confluence-mcp --includes "listSpaces,createPage,getSpaceContent"

# Generate all tools except health checks
./bin/mcpfather -i use-cases/swaggers/confluence-server-v10.2.14.oas.v3.0.1.json \
    -o use-cases/confluence-mcp --excludes "healthCheck,status"

# Generate all tools except a few
./bin/mcpfather -i use-cases/swaggers/confluence-server-v10.2.14.oas.v3.0.1.json \
    -o use-cases/confluence-mcp --excludes "uploadAttachment,removeLabel"

# Preview what gets included/excluded
./bin/mcpfather -i use-cases/swaggers/confluence-server-v10.2.14.oas.v3.0.1.json \
    -o use-cases/confluence-mcp --includes "listSpaces" -v
```

### Tool name truncation

Long `operationId` values are automatically truncated to 125 characters with a hash suffix to preserve uniqueness, ensuring compatibility with MCP tool name limits.

## Generated MCP Server - Configuration

| Flag | Description | Default |
|---|---|---|
| `--transport <stdio\|http\|cli>` | Transport mode | `stdio` |
| `-p, --port <number>` | HTTP server port | `8080` |
| `-v, --verbose <0-10>` | Request logging verbosity | `0` |
| `--print-default-config` | Print default config.yaml to stdout and exit | |

### Logging levels

| Level | Output |
|---|---|
| `0` | Silent |
| `1` | HTTP access log: `[http] sid=- 200 POST /mcp (1ms)` |
| `2` | MCP request log: `[mcp] tool=SearchContent args={...}`, upstream method + URL |
| `3` | + upstream query params |
| `5` | + request/response headers |
| `7` | + request/response body |
| `9` | + pretty-printed JSON body |
| `10` | Same as 9 (full debug) |

### TFS — Temporary File System (Data Plane)

MCP speaks JSON-RPC 2.0 at `/mcp` — a **control plane** that carries structured tool invocations. But OpenAPI specs often include file download/upload operations that transfer raw binary payloads. Pushing multi-megabyte blobs through JSON-RPC is inefficient and breaks streaming semantics.

MCPFather solves this with a **dual-plane architecture**:

| Plane | Protocol | Endpoint | Purpose |
|---|---|---|---|
| **Control** | JSON-RPC 2.0 | `/mcp` | Tool discovery, typed arguments, structured results |
| **Data** | REST | `/_/tfs/*` | Binary file upload and time-limited downloads |

**How it works:**

1. **Generator stage** — MCPFather detects OpenAPI operations that produce/consume binary content (e.g. `produces: application/octet-stream`, multipart form upload). These become MCP tools that return a **FileRef** (`file://` URI) instead of inline base64 data.

2. **At runtime** — Raw HTTP downloads and relay file outputs are stored at `~/.{app}/tfs/download/<tool>/<request_id>_<timestamp>.<ext>`. The URL uses the same relative path with a download token:
   ```json
   {"name":"42_20261220T204100123456789+0800.pdf","url":"http://localhost:8080/_/tfs/download/DownloadReport/42_20261220T204100123456789+0800.pdf?token=..."}
   ```

3. **Upload reverse** — The MCP client uploads a file via `POST /_/tfs/upload/{id}`, the tool invocation receives the file path, and the server forwards the binary upstream.

The download filename keeps the source extension. Exclusive staging protects concurrent writes from overwriting an existing download. Signed downloads can be repeated until their TTL expires (30 minutes by default). A successful GET does not reset the TTL or remove the file.

**Configuration** (`config.yaml`):
```yaml
server:
  tfs:
    enabled: true   # set false to disable the data plane (pure JSON-RPC mode)
    clean_job_ttl_seconds: "1800"
```

> The TFS REST API is part of the same HTTP server (same port) as `/mcp`. No additional ports or services needed.

### Environment variables

**Auth Layers at a Glance — frontend validates inbound, backend authenticates outbound:**

| Layer | Config YAML path | Env var prefix | Role |
|---|---|---|---|
| **Server** | `server.auth.oidc` | `MCP__SERVER__AUTH__OIDC__*` | Validates AI agent bearer tokens (inbound) |
| **Upstream OIDC** | `upstream.<name>.auth.oidc` | `MCP__UPSTREAM__<NAME>__AUTH__OIDC__*` | OIDC credentials scoped to a backend |
| **Upstream Static** | `upstream.default.auth.static` | `MCP__UPSTREAM__DEFAULT__AUTH__STATIC__*` | Server's own static token/cookie for upstream APIs |

> The AI agent's inbound token is **never** forwarded upstream (MCP spec: Token Passthrough Prohibition).

**Frontend (inbound) env vars:**

| Variable | Description |
|---|---|
| `MCP__SERVER__AUTH__OIDC__ENABLED` | Enable JWT bearer validation for inbound requests |
| `MCP__SERVER__AUTH__OIDC__DISCOVERY_URL` | Full OIDC discovery URL for the issuer and JWKS |
| `MCP__SERVER__AUTH__OIDC__AUDIENCE` | Expected `aud` claim; also the RFC 9728 resource identifier |

**Backend (outbound) env vars:**

| Variable | Description |
|---|---|
| `MCP__UPSTREAM__DEFAULT__ENDPOINT` | Base URL of the upstream API (default: `https://httpbin.org/anything`) |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_ID` | OIDC client ID for `upstream.default.auth.oidc` |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_SECRET` | OIDC client secret for `client_secret_basic` |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__DISCOVERY_URL` | Full OIDC discovery URL for the default backend |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__AUTH_METHOD` | Client authentication method, such as `client_secret_basic` or `private_key_jwt` |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_PRIVATE_KEY` | Inline RSA PEM for `private_key_jwt` (RS256) |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_PRIVATE_KEY_FILE` | Path to an RSA PEM file |
| `MCP__UPSTREAM__DEFAULT__AUTH__OIDC__SCOPES` | Optional space-separated OAuth scopes |
| `MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN` | Static web token for upstream auth |
| `MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE` | Path to a file containing the web token |
| `MCP__UPSTREAM__DEFAULT__AUTH__STATIC__COOKIE_TOKEN` | Cookie token for upstream session auth |
| `MCP__UPSTREAM__DEFAULT__AUTH__STATIC__COOKIE_TOKEN_FILE` | Path to a file containing the cookie token |
| ... | ... |

Use `--config` (`-c`) for the main YAML and `--env-file` (`-E`) for a mounted `KEY=VALUE` file. Process environment overrides the env file, which overrides YAML. YAML values can reference `${NAME}` or use `${NAME:-default}`. Empty or unset variables use the specified default. Use snake_case configuration keys and uppercase environment names, with `__` separating nested keys.

### Upstream token acquisition

1. **OIDC** uses the `client_credentials` grant. The MCP server requires a valid access token before it forwards the request and caches tokens separately for each backend.
2. **Static** checks the backend's `web_token` first, including environment overrides, then reads `web_token_file`. If both are empty it sends an empty Bearer credential and logs a warning. Set `cookie_token` or `cookie_token_file` for cookies. An OIDC-enabled backend requires its OIDC token even when a static web token is configured.

```yaml
upstream:
  default:
    endpoint: https://api.example.com
    auth:
      oidc:
        enabled: true
        discovery_url: https://iam.example.com/.well-known/openid-configuration
        client_id: mcpfather-client
        auth_method: private_key_jwt
        client_private_key: ${MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_PRIVATE_KEY}
        client_private_key_file: /path/key.pem
```

For `private_key_jwt`, the server uses `client_private_key` first, including an environment-provided value. If it is empty, the server reads `client_private_key_file`. If both are missing, the request fails before forwarding. For `client_secret_basic`, set `client_secret` or the backend's corresponding environment variable. For another backend, replace `DEFAULT` in the environment variable names with that backend's name in uppercase.

The AI agent's own Authorization header is deliberately excluded from upstream forwarding (MCP spec: Token Passthrough Prohibition).

### Token format

- The token value is inspected for a recognized prefix. If the value already starts with `Bearer ` or `Basic ` (case-insensitive), it is used as-is in the `Authorization` header. Otherwise, `Bearer ` is automatically prepended.

### Tool filtering

- For specs with many operations, limit which tools AI agents can discover via an optional config file:

```sh
# Print the default config template
use-cases/confluence-mcp/bin/confluence-mcp --print-default-config

# Edit: ~/.confluence-mcp/config.yaml and list only the tools you want
```

- `$HOME/.{serviceName}/config.yaml`:

```yaml
# ---- Native MCP Tools ----
native_tools:
  expose:
    # When true, all native tools are registered by default
    # (individual tools can be hidden via excludes).
    # When false (the default), only tools listed in includes
    # are exposed.
    register_all_tools_by_default: false

    # Explicitly expose these tools (operationId values).
    # Takes precedence: tools listed here are always exposed,
    # even if register_all_tools_by_default is false.
    includes:
      - ListSpaces
      - SearchContent

    # Explicitly hide these tools from external agents (operationId values).
    # Takes precedence over register_all_tools_by_default.
    # A tool listed in BOTH includes and excludes will cause
    # the server to fail at startup.
    excludes: []
```

- When `tools.expose.include` is non-empty, only those tools are registered with the MCP server and shown in `-t cli list`. When absent or empty, all tools are available.

### Virtual Tools (Composition)

- Compose multiple native tools into a single AI-callable tool via a declarative 5-step pipeline DSL. Add a `virtualTools` list to your config file:

- Real Enterprise Virtual Tools definitions:
  - [sonarqube-example-config.yaml](./pkg/generator/skills/virtual-tool-creator/resources/sonarqube-example-config.yaml#L130)
  - [sonatypenexus-example-config.yaml](./pkg/generator/skills/virtual-tool-creator/resources/sonatypenexus-example-config.yaml#L141)
  - [sonatypeiq-example-config.yaml](./pkg/generator/skills/virtual-tool-creator/resources/sonatypeiq-example-config.yaml#L126)

`~/.test-verify-v2/config.yaml`:

```yaml
# ---- Virtual Tools ----
# Compose multiple native tools into a single virtual tool via a declarative
# e.g: 5-step pipeline (call → jq → foreach → emit → return).
# Schema: https://github.com/flowgent-labs/mcpfather/blob/main/.agents/skills/virtual-tool-creator/resources/dsl-schema.json
virtual_tools:
  - id: getData
    kind: call
    spec:
      tool: GetData
      parse: json
      args:
        id: $input.dataId
  - id: enrich
    kind: foreach
    spec:
      in: $getData.items
      as: item
      concurrency: 8
      preserveOrder: true
      pipeline:
        - id: getDetail
          kind: call
          spec:
            tool: GetItemDetail
            args:
              id: $item.id
        - id: emitEnriched
          kind: emit
          spec:
            from: $item
            vars:
              detail: $getDetail
            expr: '. + {detail: $detail}'
  - id: done
    kind: return
    spec:
      from: $enrich
```

- Pipeline step kinds: `call` (invoke an MCP tool), `http` (direct HTTP API call on a named upstream), `jq` (jq expression transform), `foreach` (concurrent iteration over arrays), `emit` (output within foreach), and `return` (final result). Full documentation in [.agents/skills/virtual-tool-creator/](.agents/skills/virtual-tool-creator/).
- HTTP step outputs use `{body, headers}`; reference payloads as `$stepId.body` and response headers as `$stepId.headers.<Header-Name>`.

#### HTTP node connection pool, timeout, and retry

Define reusable policies once and select them from an HTTP node. `dial_timeout`
limits TCP connection establishment; `request_timeout` limits one complete
attempt, including reading the response body. Retry has its own total budget.

```yaml
middleware:
  http_client_pool:
    large:
      max_idle_conns: 128          # reusable idle connections across all upstream hosts
      max_idle_conns_per_host: 32  # reusable idle connections retained per upstream host
      max_conns_per_host: 64       # hard cap: active + dialing + idle connections per host
      dial_timeout: 10s            # TCP connection establishment timeout
      request_timeout: 60s         # complete attempt, including response-body reads
    medium:
      max_idle_conns: 64
      max_idle_conns_per_host: 16
      max_conns_per_host: 32
      dial_timeout: 5s
      request_timeout: 30s
    small:
      max_idle_conns: 16
      max_idle_conns_per_host: 4
      max_conns_per_host: 8
      dial_timeout: 3s
      request_timeout: 15s
  retry:
    reliable:
      max_retries: 4               # extra attempts after the first request
      max_elapsed_time: 30s        # hard budget for all attempts and backoff
    standard:
      max_retries: 2
      max_elapsed_time: 15s
    besteffort:
      max_retries: 0

# Select one policy from each group in an HTTP pipeline step:
virtual_tools:
  - name: fetch_issues
    input_schema: {type: object}
    pipeline:
      - id: request
        kind: http
        spec:
          upstream: default
          pool: medium
          retry: standard
          method: GET
          path: /api/issues
      - id: done
        kind: return
        spec:
          from: $request.body
```

The QoS-style names communicate retry intent without promising application-level
success. Omitted references use process-wide built-ins: pool limits `32/32/32`,
disabled request timeout, and `max_retries: 0`.

#### MCP proxy steps

`kind: proxy` publishes a tool with a local name and a validated `input_schema`, then calls one configured tool on a remote MCP server. Agents discover the local tools through the gateway's `tools/list`.

| Field | Purpose |
|---|---|
| `spec.backend` | Named `kind: upstream` backend. Its `endpoint` is the MCP URL, and its `transport` selects the connection. |
| `spec.tool` | Optional fixed tool name. Defaults to the enclosing virtual tool's name. |
| `spec.vars` | Upstream argument names mapped to static values or pipeline references. Omit it for a tool with no arguments. |
| `spec.timeout` | Time budget for the direct call or for waiting for Relay. Defaults to `30s`. |
| `spec.max_response_bytes` | Per-response HTTP body limit at MCPFather. Defaults to 1 MiB. |

MCPFather applies schema defaults and rejects undeclared arguments. The public tool `clickhouse_select_columns` sets `spec.backend: clickhouse-mcp` and `spec.tool: run_query`. With `backends.clickhouse-mcp.transport: relay-bridge`, MCPFather sends `tools/call` with `params.name: clickhouse-mcp__run_query` to the Bridge. The Bridge forwards the packet, and the host Relay uses `clickhouse-mcp` to select its backend and forwards `run_query` to the configured endpoint. Set additional hop prefixes with `backends.<name>.via`. For example, `via: [relay-west]` sends `relay-west__clickhouse-mcp__run_query`.

The [ClickHouse example](./pkg/generator/skills/virtual-tool-creator/resources/clickhouse-proxy-example-config.yaml) follows the PostgreSQL query layout. Use `clickhouse_select_columns` to inspect a table and `clickhouse_select_group` to count rows by `trace_id`, `version_id`, and `business_date`. Both require `database` and `table_name`. The example databases are `etl_dev` and `etl_uat`. The `clickhouse_select_group_platdev` and `clickhouse_select_top_platdev` tools fix the database to `etl_dev`. The top-rows tool accepts an enumerated `columns` list and defaults to the three grouping columns. Group and top-rows queries return 10 rows by default and accept up to 200.

In mailbox mode, configure the ClickHouse endpoint and credentials in the final Relay's `relayer.backends.clickhouse-mcp`. For a direct connection, set `transport: local` or omit `transport`. For an HTTPS CONNECT tunnel, keep the upstream's HTTPS `endpoint`, select the Relay with `transport`, and set `relay_protocol: connect` on that Relay backend. Configure credentials for each connection and allow the HTTPS authorities on the Relay host. [Relay configuration](https://github.com/flowgent-labs/mcp-relay)

#### Command steps

`kind: command` runs a fixed executable and requires `transport`. A local command uses the built-in `local` transport and checks rendered argv and environment variables against its permissions. A remote command selects a named Relay transport and sends MCP JSON-RPC `tools/call`. Its namespace is the command backend name, and rendered argv goes in `params.arguments`.

```yaml
backends:
  relay-bridge:
    kind: relay
    endpoint: https://relay.internal:8080/
    tls:
      verify: true
  clickhouse-mcp:
    kind: upstream
    endpoint: https://clickhouse-mcp.internal/mcp
    transport: relay-bridge
  command-local:
    kind: command
    transport: local
    timeout: 30s
    permissions:
      prefix_envs: [KUBE_, KUBECONFIG]
      allow: ["Bash(gcloud *)", "Bash(kubectl *)"]
      deny: ["Read(./.env)"]
  command-remote:
    kind: command
    transport: relay-bridge
    timeout: 30s
    file_max_bytes: 134217728
```

Set `spec.backend` to the command backend name. Configure that same backend name on the Relay host for remote commands. The virtual tool's optional `namespace` controls the public name independently of the execution backend. JSON-RPC remote commands use the Relay backend's TLS and credentials. A command using HTTPS CONNECT sets its own HTTPS `endpoint` and target credentials. The Relay host still enforces its local permission policy.

TLS follows the endpoint scheme and verifies HTTPS peers by default. The `tls` object supports `enabled`, `verify`, `ca_cert`, `client_cert`, `client_key`, and `server_name`. Certificate and key fields take local file paths. Local commands cannot specify `tls` or `auth`.

For JSON-RPC relay, `backends.relay-bridge.auth` authenticates the Bridge connection. Configure the actual MCP upstream's credentials in the destination Relay Server's `relayer.backends`. In a direct or HTTPS CONNECT route, the upstream backend's `auth` authenticates the actual upstream. CONNECT sends the Relay credential in the proxy handshake and the target credential inside the tunnel.

Credentials can come from `auth.oidc.client_secret_env` or `auth.static.web_token_env` and `cookie_token_env`. These fields name environment variables. For raw MCP JSON-RPC forwarding, set `strip_meta: false` to retain the full protocol metadata object.

Keep flags, subcommands and `--` static. Templates supply values only, such as `'--namespace={{.input.namespace}}'`. MCPFather validates declared inputs against `input_schema`, rejects control characters and leading dashes in rendered values, and enforces 4,096 bytes per argument and 16,384 bytes overall. Relay Server rechecks argv with its own flag allowlist and does not expand `$VAR` in arguments. Override `backends.relay-bridge.endpoint` with `MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT`.

Inline output is the default and can be selected with `output_mode: inline`. It provides `exit_code`, `stdout`, and `stderr`. Each stream is capped at 1 MiB. A nonzero exit code still produces a step result. With `parse: json`, valid JSON is decoded and incomplete or invalid JSON is retained as text.

Set `output_mode: file` on a JSON-RPC command to publish its file through the server's TFS. The relay chooses the source path and size limit. MCPFather copies the source into its tool's download directory, keeps the source extension, and exposes `artifact.url`. This mode requires `server.tfs.enabled`.

Existing configurations can use the nested `output` mapping for explicit artifact options. File output with `output.workdir` and a relative `output.path` provides `artifact.local_path`. An existing destination causes an error. Direct mode streams stdout to the local artifact. JSON-RPC mode with a workdir also exposes the local file content as `stdout` for jq. A command execution failure exposes `error.data` in the MCP tool error's structured content.

`gcp_log_query` uses `gcloud` on the relay and returns artifact metadata with a TFS URL. Set `YOUR_GCP_PROJECT` before using it. The default query requests 1,000 entries at severity WARNING or higher from the last 60 minutes. Set `limit` to any positive integer to override the default. Set `lookback_minutes` for a different window or provide `start_time` and `end_time` as UTC timestamps in `YYYY-MM-DDTHH:MM:SSZ` format. Pass an empty `filter` to include all severities. [Example YAML](./pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml) · [Cloud Logging time filters](https://docs.cloud.google.com/logging/docs/view/logging-query-language#timestamp)

The general GCP log tools accept `resource_type` values `k8s_container`, `bigquery_table` (BigQuery Storage API), and `cloudsql_database`. The exact filter values are `xxx-12345-platdev` for `project_id`, `europe-west2` or `us-west1` for `location`, and `platdev` for `cluster_name`. The `*_for_platdev` tools are scoped to that GKE cluster and require `namespace: xxx-backend` or `namespace: xxx-flink-dev`. `project_id` filters the log resource, not the configured `gcloud --project` scope. `location` maps to `resource.labels.region` for Cloud SQL, and GKE namespaces map to `resource.labels.namespace_name`. [Cloud Logging resource fields](https://docs.cloud.google.com/logging/docs/api/v2/resource-list) · [BigQuery audit logs](https://docs.cloud.google.com/bigquery/docs/reference/auditlogs#auditlog_format)

For `deployment_name`, `pod_name`, `container_name`, `deployment_labels`, and `pod_labels`, plain values use equality and values starting with `^` use a [Cloud Logging regular expression](https://docs.cloud.google.com/logging/docs/view/logging-query-language#regular-expressions). `deployment_name` requires a Pod label named `deployment`. Both label maps match `labels."k8s-pod/<key>"` and do not accept the `type` key. `deployment_labels` matches labels from the Deployment's Pod template, not labels present only on the Deployment object. All selectors combine with `AND`, together with `keyword` ([case-insensitive substring search](https://docs.cloud.google.com/logging/docs/view/building-queries)) and UTC time bounds. Set the minimum `severity` to `DEFAULT`, `INFO`, or `WARNING` rather than using a raw `filter`.

```yaml
# gcp_log_query (or gcp_log_download)
resource_type: k8s_container
project_id: "xxx-12345-platdev"
location: "europe-west2"
cluster_name: "platdev"
namespace: "xxx-flink-dev"
pod_labels: {app: "^xxx-etl-abcd1234-xx"}
severity: DEFAULT
keyword: "Flink job 业务关键字"
start_time: "2026-12-20T01:00:00Z"
end_time: "2026-12-20T02:00:00Z"
```

```yaml
# gcp_log_query_with_containername_for_platdev (or gcp_log_query)
namespace: "xxx-backend"
container_name: "^worker-"
keyword: "connection reset"
start_time: "2026-12-20T01:00:00Z"
end_time: "2026-12-20T02:00:00Z"
```

`gcp_log_download` accepts the same query inputs. Both GCP tools use `backend: command-exec`, which delegates to `backends.relay-bridge`. Set that Relay backend's endpoint to its HTTP address. On Relay Server, allow `gcloud` under the `command-exec` backend's permissions, run it under an account with Cloud Logging read permissions, and ensure the returned `artifact.vm_path` is readable by MCPFather. Both tools copy the file into TFS, and `gcp_log_download` returns `Please read this result file: <TFS address>`. TFS uses `server.tfs.base_uri` when configured, derives the URL from the incoming HTTP request otherwise, and uses a local file URI for CLI calls without a public base URI. The signed HTTP URL can be reused within the TFS retention period. [Download YAML](./pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml)

#### Cloud Storage files

Add the [GCS virtual-tool example](./pkg/generator/skills/virtual-tool-creator/resources/gcp-storage-example-config.yaml) to the generated server. The general tools take separate `bucket` and `objectPath` fields and build one exact object URI internally.

- `gcp_gs_cat` accepts `{"bucket":"my-bucket","objectPath":"jobs/manifest.json"}` and returns up to 64 KiB of UTF-8 text inline.
- `gcp_gs_download` accepts `{"bucket":"my-bucket","objectPath":"jobs/flink-job.jar"}` and returns signed TFS artifact metadata. `gcloud storage cp` streams to stdout, and Relay keeps stderr out of the file. The default size limit is 128 MiB. Configure `spec.output.max_bytes` and the Relay command backend's `file_max_bytes` for larger transfers. Set the Relay command and Bridge timeouts to accommodate long transfers. Failed or oversized transfers do not return a download URL.

`gcp_gs_cat_etl_platdev` and `gcp_gs_download_etl_platdev` use the fixed bucket `xxx-etl-dev`. Pass only `objectPath`, for example `{"objectPath":"jobs/deployed.json"}`. To add an environment variant, set its fixed bucket in the URI-building step.

Install `gcloud` on the Relay host and use an account with object-read access on the intended buckets. The updated Relay must support `output.stream: stdout`. If you override the default `gcloud` flag policy, include `--range`, `--quiet`, and `--verbosity`. [Cloud Storage reads](https://docs.cloud.google.com/storage/docs/streaming-reads)

A `gs://bucket/object` URI already identifies the object. Ordinary object reads use the Relay account's credentials, not a caller-supplied project ID. For a Requester Pays bucket, configure a fixed `--billing-project=YOUR_BILLING_PROJECT` flag on the command and allow that flag in Relay. The executing account needs permission to use that billing project. [Requester Pays](https://docs.cloud.google.com/storage/docs/requester-pays)

#### Cloud SQL and BigQuery queries

Add the [PostgreSQL](./pkg/generator/skills/virtual-tool-creator/resources/gcp-pg-query-example-config.yaml) and [BigQuery](./pkg/generator/skills/virtual-tool-creator/resources/gcp-bq-query-example-config.yaml) examples to the generated server. Each tool uses a fixed SQL template; none accepts raw SQL or caller-defined conditions.

- PostgreSQL: The `gcp_pg_select_*` tools use BigQuery `EXTERNAL_QUERY`, not a direct PostgreSQL session. The general tools enumerate two example projects, instances, and databases. In the template, map each allowed `project_id:instance_name:database` combination to the location and ID of an existing BigQuery Connection; the agent never supplies a connection ID. Unknown combinations fail before reaching Relay. Configure the Connection with a PostgreSQL user that has only the required `SELECT` privileges.
- BigQuery: The `gcp_bq_select_*` tools take `project_id`, `dataset`, and `table_name`. The example projects are `xxx-12345-platdev` and `xxx-12345-platuat`; the example datasets are `etl_dev` and `etl_uat`. The DDL tool reads one metadata row, not a DDL command. If the dataset requires an explicit location, set a fixed `--location` in the template.

The `*_platdev` tools default to their configured target and reject overrides. Replace the instance, connection, and dataset placeholders before use. Group and top queries accept `limit` (default 10, maximum 200). Grouped results are ordered by descending `version_id`; top queries do not specify order. The row limit does not cap scanned bytes; `gcloud alpha bq query` does not expose the separate `bq` binary's `--maximum_bytes_billed` option.

Both templates execute `gcloud alpha bq query` as a literal argv, without a shell wrapper or a separate `psql` or `bq` binary. Use a recent Cloud SDK with the `alpha` component and verify `gcloud alpha bq query --help` on the Relay host. With a custom Relay policy, allow `Bash(gcloud alpha bq query *)` and the flags `--project`, `--location`, `--format`, `--quiet`, and `--no-use-legacy-sql`. Restrict query-job, dataset, and Connection access through IAM. [gcloud query reference](https://docs.cloud.google.cn/sdk/gcloud/reference/alpha/bq/query) · [Cloud SQL federated queries](https://docs.cloud.google.com/bigquery/docs/cloud-sql-federated-queries)

#### Namespaces on forwarded MCP calls

When a native tool or an HTTP pipeline step forwards a JSON-RPC 2.0 `tools/call`, MCPFather prefixes the outbound `params.name` with the selected backend key when that backend is a Relay. Generated native tools use `default`. An HTTP step with `upstream: sonarqube` sends a tool name such as `sonarqube__issues`. Protocol metadata is preserved, and legacy routing and credential keys are removed from `_meta`.

The examples set `settings.namespace_separator` to `"__"` (the default). Set it to `"_"` for single-underscore peers. MCPFather resolves the separator from `routing.namespace_separator`, then `settings.namespace_separator`, then the older root `namespace_separator` key. The environment overrides follow the same order, starting with `MCP__ROUTING__NAMESPACE_SEPARATOR`. Configure the same value in each Relay Server's `relayer.namespace_separator` along the route. Each hop splits at the first occurrence. Backend and virtual-tool namespace identifiers cannot contain the active delimiter or end in an underscore. Tool suffixes retain every underscore. Changing the separator changes the names advertised to clients. The [legacy fixtures](pkg/generator/skills/virtual-tool-creator/resources/legacy/) preserve the older `upstream` format for comparison and integration tests.

See the [AgentGateway comparison](docs/advantages/VS-AgentGateway.md) for the separate roles of perimeter gateways and business tool pipelines.

```yaml
backends:
  sonarqube:
    kind: relay
    endpoint: https://sonarqube-mcp.example.com
virtual_tools:
  - name: forward_sonarqube_call
    input_schema:
      type: object
      required: [request]
      properties:
        request: {type: object, description: A JSON-RPC 2.0 tools/call request}
    pipeline:
      - id: sonar
        kind: http
        spec:
          upstream: sonarqube
          method: POST
          path: /mcp
          body: $input.request
          parse: json
      - id: done
        kind: return
        spec: {from: $sonar.body}
```

#### Kubernetes and Flink troubleshooting

Add the example entries to `virtual_tools` in the generated server's `config.yaml` and set `backends.relay-bridge.endpoint`. The basic and Flink command steps use `backend: command-exec`, which delegates to that Relay. Install `kubectl` and, for the Envoy route tool, `egctl` on the relay execution host. Start Relay Server with `MCP_RELAY_COMMAND_ENV_KUBECONFIG="$HOME/.kube/config.gke.myproject_automation"` and `MCP_RELAY_COMMAND_ENV_KUBE_LOG_LEVEL=1`. Relay expands each requested environment value using its execution environment and matches it against the corresponding exported command value. Generic tools accept `namespace`; `*_for_platdev` examples fix it in the pipeline. Use `k8s_basic_configmap_yaml` for the full ConfigMap and `k8s_flink_deployment_describe` for an application-mode FlinkDeployment. [Basic diagnostic YAML](./pkg/generator/skills/virtual-tool-creator/resources/k8s-basic-diagnosis-example-config.yaml)

The DNS probe runs `nslookup` for a Service name or reads `/etc/resolv.conf` from the configured diagnostics Pod. Set the allowed probe namespace, Pod, container and cluster domain in the recipe, and scope the probe credential to the intended Pod and `pods/exec`. The Envoy route tool takes its own `namespace` and `pod` and uses `egctl` to port-forward to the configured proxy's admin endpoint. [Kubernetes DNS diagnostics](https://kubernetes.io/docs/tasks/administer-cluster/dns-debugging-resolution/) · [Envoy Gateway egctl](https://gateway.envoyproxy.io/docs/tasks/operations/egctl/)

For distroless workloads, explicitly enable `k8s_basic_dns_lookup_ephemeral` and grant the configured kubeconfig access to the intended Pods, the `pods/ephemeralcontainers` subresource, and attach and log access for the debug session. The tool uses kubectl's built-in restricted profile with a non-root BusyBox image. Supply the target Pod's `namespace` and `pod` plus the Service `name`. Set `service_namespace` when the Service lives in another namespace. The tool attaches non-interactively and runs a single DNS lookup in the Pod's network. [Kubernetes ephemeral container diagnostics](https://kubernetes.io/docs/tasks/debug/debug-application/debug-running-pod/#debugging-with-an-ephemeral-debug-container)

`k8s_basic_pod_logs` requires either `pod` or `deployment`. When given a Deployment, kubectl selects one of its Pods. The default namespace is `workloads`, and `previous: true` reads the previous container instance. Both this tool and `k8s_flink_deployment_logs` default to the last 30 minutes and 200 lines. Use `lookback_minutes`, `tail_lines`, `limit_bytes` and `timestamps` to control the output, or supply a UTC `start_time` for a specific starting timestamp. [kubectl logs reference](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_logs/)

Flink job tools support only application-mode `FlinkDeployment` resources (`spec.job` must be set). Apply and delete remain disabled by default. Apply accepts `manifest_stdin_base64` (single-line standard Base64, up to 64 KiB decoded) and uses `kubectl create -f - --dry-run=client` to validate one named resource in the approved namespace. It checks the existing target, then passes only the validated object to `kubectl apply -f -` on stdin. No temporary manifest path or shell expansion is required. Delete takes `name`, checks the existing resource, and does not wait for reconciliation. Update Relay Server to a version that supports `stdin_base64` before enabling apply. Require review and use narrowly scoped kubeconfig permissions and cluster admission policies for agent-generated manifests. [Flink diagnostic and lifecycle YAML](./pkg/generator/skills/virtual-tool-creator/resources/k8s-flink-diagnosis-example-config.yaml)

## Generated MCP Server - Agent Integration

### OpenCode

- `~/.config/opencode/opencode.json`:

```json
{
  "mcp": {
    "confluence-mcp": {
      "type": "local",
      "command": ["bash", "-c", "/path/to/confluence-mcp"],
      "args": ["--transport", "stdio"],
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      },
      "enabled": true
    }
  }
}
```

### Claude Code

- `~/.claude.json`:

```json
{
  "mcpServers": {
    "confluence-mcp": {
      "command": "/path/to/confluence-mcp",
      "args": ["--transport", "stdio"],
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      }
    }
  }
}
```

### Codex CLI

- `~/.codex/config.toml`:

```toml
[mcp_servers.confluence-mcp]
url = "http://localhost:8080/mcp"
web_token_env_var = "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN"
```

### Cursor

- `~/.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "confluence-mcp": {
      "command": "/path/to/confluence-mcp",
      "args": ["--transport", "stdio"],
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      }
    }
  }
}
```

### OpenCode (Remote)

- `~/.config/opencode/opencode.json`:

```json
{
  "mcp": {
    "confluence-mcp": {
      "type": "remote",
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      }
    }
  }
}
```

### Claude Code (Remote)

- `~/.claude.json` (User MCPs):

```json
{
  "mcpServers": {
    "confluence-mcp": {
      "url": "http://localhost:8080/mcp",
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      }
    }
  }
}
```

### Codex CLI (Remote)

- `~/.codex/config.toml`:

```toml
[mcp_servers.confluence-mcp]
url = "http://localhost:8080/mcp"
web_token_env_var = "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN"
```

### Cursor (Remote)

- `~/.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "confluence-mcp": {
      "url": "http://localhost:8080/mcp",
      "env": {
        "MCP__UPSTREAM__DEFAULT__ENDPOINT": "https://api.example.com",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN": "your-token",
        "MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN_FILE": "/path/to/fallback/.credentials"
      }
    }
  }
}
```

## Docker Deployment

The generated Docker image is a static binary on `scratch` — no shell, no tools.
Configure via environment variables and a volume-mounted config file.

```sh
# 1. Prepare config
mkdir -p ~/.my-mcp-server
cp config.yaml ~/.my-mcp-server/config.yaml

# 2. Run (HOME is required — the server resolves $HOME/.<serviceName>/config.yaml)
docker run -d --name my-mcp-server \
    --restart unless-stopped \
    -e HOME=/home/mcp \
    -e MCP__UPSTREAM__DEFAULT__ENDPOINT="https://api.example.com" \
    -e MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN="your-token" \
    -v ~/.my-mcp-server:/home/mcp/.my-mcp-server \
    -p 8080:8080 -p 9991:9991 \
    ghcr.io/<YOUR_ORG>/my-mcp-server:v1.0.0
```

> **Note**: `-e HOME=/home/mcp` is mandatory. The `scratch` image has no environment
> variables; without `HOME`, `os.UserHomeDir()` fails and the server exits immediately.

## Helm Deployment

Generated MCP servers ship with an embedded Helm chart under `deploy/helm/`.
Repository releases include the MCPFather generator image and a runnable `mcpfather-example` server image with its matching Helm chart. [CI and release workflow](.github/workflows/README.md)

```sh
# Fill the needed entries from deploy/helm/bootstrap/my-mcp-server.env.example.
bash deploy/helm/bootstrap/secret-setup.sh --env-file /path/to/mcp.env kubernetes \
  --namespace default | kubectl apply --server-side -f -

helm upgrade --install --namespace default \
  my-mcp-server ./deploy/helm \
  --set image.repository=ghcr.io/<YOUR_ORG>/my-mcp-server \
  --set image.tag=v1.0.0 \
  --set mcp_config.upstream.default.endpoint=https://api.example.com
```

Run `secret-setup.sh` before Helm installation. For `gcp`, `aws`, `azure`, `alicloud`, or `vault`, save the script's non-secret Helm output as `credentials-values.yaml`. Pass it directly to Helm with `-f`, or use the generated Makefile:

```sh
make deploy HELM_NAMESPACE=default HELM_VALUES=values.prod.yaml HELM_SECRET_VALUES=credentials-values.yaml
```

`HELM_VALUES` supplies the chart overrides and `HELM_SECRET_VALUES` supplies the bootstrap-generated provider settings. For Kubernetes, apply the Secret manifest as shown above and omit `HELM_SECRET_VALUES`. The Makefile is a convenience target that builds the image locally and calls Helm. Use Helm directly for an existing image. Configure the selected provider's CSI driver or Vault Agent Injector and its read identity first. The application reads the mounted `/var/secret/<mcp-server-name>.secret.env` via `--env-file`.

Configure Helm OIDC under `mcp_config.upstream.<name>.auth.oidc` using the same fields and defaults as `config.yaml`. Use `client_secret_basic` (default) or `private_key_jwt`. Put credentials in the bundle with the backend's `MCP__UPSTREAM__<NAME>__AUTH__OIDC__*` prefix. Use a quoted PEM with `\n` escapes or set `client_private_key_file` to a mounted PEM. For AWS cross-account replication, supply a precreated replica ARN in the primary region in addition to the role and restriction you want.

For Azure, set `secret.azure.clientId` or the service account's `azure.workload.identity/client-id` annotation. For Alibaba Cloud, configure cross-region synchronization on the KMS instances first. When replica options are supplied, the script verifies that the newly published version reached those replicas.

The example chart serves the integration OpenAPI fixture. Build and publish the generated server image for your own OpenAPI spec to the registry selected in your Helm values.

## References swaggers

### Atlassian - Jira

- Server edition (more: [developer.atlassian.com/server](https://developer.atlassian.com/server))
  - [jira_software_dc_10007_swagger.v3.json](https://dac-static.atlassian.com/server/jira/platform/jira_software_dc_10007_swagger.v3.json) (v10.7.4)
  - [jira_software_dc_11002_swagger.v3.json](https://dac-static.atlassian.com/server/jira/platform/jira_software_dc_11002_swagger.v3.json) (v11.2.1)
    - Other MCP refer: [context7 OpenAPI](https://context7.com/openapi/dac-static_atlassian_server_jira_platform_jira_software_dc_11002_swagger_v3_json)
    - Older specs refer: [jira-rest-plugin.wadl](https://docs.atlassian.com/jira/REST/server/jira-rest-plugin.wadl)

- Cloud edition (More: [developer.atlassian.com/cloud](https://developer.atlassian.com/cloud))
  - [Jira Software REST API intro](https://developer.atlassian.com/cloud/jira/software/rest/intro/#introduction)
  - [swagger.v3.json](https://dac-static.atlassian.com/cloud/jira/software/swagger.v3.json)

### Atlassian - Confluence

- Server edition (More: [developer.atlassian.com/server](https://developer.atlassian.com/server))
  - [Confluence REST v10.2.14 intro](https://developer.atlassian.com/server/confluence/rest/v10214/intro/#about)
  - [10.2.14.swagger.v3.json](https://dac-static.atlassian.com/server/confluence/10.2.14.swagger.v3.json)
    - more docs: [developer.atlassian.com/cloud](https://developer.atlassian.com/cloud)

- Cloud edition (More: [developer.atlassian.com/cloud](https://developer.atlassian.com/cloud))
  - [Confluence REST v2 intro](https://developer.atlassian.com/cloud/confluence/rest/v2/intro/)
  - [openapi-v2.v3.json](https://dac-static.atlassian.com/cloud/confluence/openapi-v2.v3.json)

### Sonatype - IQ

- [IQ API reference](https://help.sonatype.com/en/iq-api-reference.html)
- [iq-api.json (latest)](https://sonatype.github.io/sonatype-documentation/api/iq/latest/iq-api.json)
- [iq-api.json (1.204.2-01)](https://sonatype.github.io/sonatype-documentation/api/iq/1.204.2-01/iq-api.json)
- [iq-api.json (1.203.0-01)](https://sonatype.github.io/sonatype-documentation/api/iq/1.203.0-01/iq-api.json)

### Sonatype - Nexus Repository

- [Nexus Repository API reference](https://help.sonatype.com/en/api-reference.html)
- [nexus-repository-api.json (latest)](https://sonatype.github.io/sonatype-documentation/api/nexus-repository/latest/nexus-repository-api.json)

### Sonarqube

- [SonarQube APIs official schema - (*No Native Swagger format*)](https://next.sonarqube.com/sonarqube/api/webservices/list?include_internals=true)
    - You can use this tool convert ([sonarqube-convert-to-oas.py](use-cases/swaggers/sonarqube/sonarqube-convert-to-oas.py)) to OAS format from [Sonarqube official schema](use-cases/swaggers/sonarqube/sonarqube-v2026.4.0.124573.webservices.json).
- ~~[SonarQube API (Page) - @Deprecated](https://next.sonarqube.com/sonarqube/web_api) (Many commonly used APIs are missing)~~
- ~~[SonarQube API (custom schema) - @Deprecated](https://next.sonarqube.com/sonarqube/api/v2/api-docs) (Many commonly used APIs are missing)~~
- ~~[sonarqube-mcp-server - @Deprecated](https://github.com/sonarsource/sonarqube-mcp-server) (official java edition)~~
- ~~[go-sonarqube-mcp-server - @Deprecated](https://github.com/flowgent-labs/go-sonarqube-mcp-server) (enhanced go edition based on official above)~~

### Github

- [Github RESTful APIs OAS schemas](https://github.com/github/rest-api-description/blob/main/descriptions-next)
    - [ghes-3.21.json](https://raw.githubusercontent.com/github/rest-api-description/refs/heads/main/descriptions-next/ghes-3.21/ghes-3.21.json)
    - Or you can also deploy the [Local official Github MCP server](https://github.com/github/github-mcp-server#local-github-mcp-server)

### Telegram

- [Telegram APIs official schema - (*No Native Swagger format*)](https://core.telegram.org/schema/json)
    - You can use this tool convert ([telegram-convert-to-oas.py](use-cases/swaggers/telegram/telegram-convert-to-oas.py)) to OAS format from [Telegram official schema](use-cases/swaggers/telegram/telegram-v20260715.schema.json).

### Binance

- [Binance APIs official schema](https://binance.github.io/binance-api-swagger/)
    - [Binance Spot APIs OAS3](https://binance.github.io/binance-api-swagger/spot_api.yaml)

## License

This project is licensed under the AGPL License, but the Generated MCP servers exception, It will use a permissive standard Apache License 2.0. — see the [LICENSE](LICENSE) file for details.

## Contact

For questions, suggestions, or support:

- **GitHub Issues**: [Create an issue](https://github.com/flowgent-labs/issues)
- **Discussions**: [Start a discussion](https://github.com/flowgent-labs/discussions)
- **Email**: <jameswong1376@gmail.com>

## Acknowledgments

This MCP server was generated by [MCPFather](https://github.com/flowgent-labs/mcpfather), an enterprise-grade OpenAPI-to-MCP code generator.

Built with these excellent open-source projects:

- [mcp-go](https://github.com/mark3labs/mcp-go) — Go SDK for the Model Context Protocol
- [OpenTelemetry](https://opentelemetry.io/) — observability framework for metrics and tracing
- [Prometheus](https://prometheus.io/) — metrics collection and alerting
- [go-jq](https://github.com/itchyny/gojq) — Pure Go implementation of jq
- [Keycloak](https://www.keycloak.org/) — Open Source Identity and Access Management
