# MCPFather Native and Virtual Tools Architecture Specification

| Metadata | Value |
|---|---|
| Status | Initial |
| Version | 1.0 |
| Updated | 2026-12-20 |
| Type | Architecture / Interface Specification |
| Scope | OpenAPI generation, native tools, virtual tools, Relay and TFS |
| Companion | [中文](Virtual-Tools-Whitepaper_ZH.md) |

Contents: [Abstract](#abstract) · [Motivation](#motivation) · [Specification](#specification) · [Rationale](#rationale) · [Backwards Compatibility](#backwards-compatibility) · [Reference Implementation](#reference-implementation) · [Security Considerations](#security-considerations) · [Test Cases](#test-cases) · [References](#references)

<a id="abstract"></a>
## Abstract

MCPFather generates a Go MCP server from a business service's OpenAPI document. The server exposes individual API operations as **native tools** and configured workflows as **virtual tools**. OpenCode, Codex, Claude Code and other MCP clients discover both through `tools/list` and invoke either kind through `tools/call`.

A virtual pipeline composes native calls, named HTTP requests, JSON transformations, fan-out and commands. JSON-RPC command steps can delegate execution to MCP Relay. The Temporary File System (TFS) returns file addresses for native binary downloads and Relay artifacts.

<a id="motivation"></a>
## Motivation

Business teams already maintain method, path and argument contracts in OpenAPI. Reusing them keeps native tool adapters aligned with the APIs. Developers can expose selected operations from Confluence, Jira, SonarQube, Sonatype IQ, Nexus or Telegram with one generator.

Multi-step workflows also need filtering and reshaping. Moving deterministic orchestration into a virtual tool keeps intermediate payloads inside the server and gives the agent one operation to call. A project summary can join project metadata with a release list and return just the published releases.

<a id="specification"></a>
## Specification

### 1. Requirement language and runtime modes

Uppercase MUST, MUST NOT, SHOULD, SHOULD NOT and MAY carry the meanings in [BCP 14](https://www.rfc-editor.org/rfc/rfc8174.html). Both versions use the same wire keys and enum values.

| Mode | Entry point | Use |
|---|---|---|
| Streamable HTTP | `--transport http`, `/mcp` | Shared server with optional inbound OIDC and TFS REST endpoints |
| stdio | `--transport stdio` | Agent launches one server session |
| CLI | `--transport cli` | Developer lists or invokes tools from a shell |

### 2. Roles and trust boundaries

| Role | Responsibility |
|---|---|
| Business service | Publishes OpenAPI and applies API authorization |
| Generator | Selects operations and emits handlers, runtime helpers, deployment files and a client script |
| Generated server | Registers tools, resolves upstream configuration and executes pipelines |
| Agent | Discovers tools and supplies inputs |
| MCP Relay Bridge / Server | Carries JSON-RPC across the shared queue and runs host-approved commands |
| TFS | Stages files and serves reusable, time-limited download URLs |

### 3. Topology and call phases

<a id="logical-view"></a>
#### 3.1 Logical overview

![MCPFather generated MCP server capabilities](assets/mcpfather-server-capabilities.svg)

| Diagram step | Call |
|---|---|
| ① | The agent sends a standard MCP JSON-RPC request. |
| ②a → ③ | A native handler binds OpenAPI inputs and sends the operation request to its business API. |
| ②b → ④ / ⑤ | A virtual tool runs its pipeline. `call` reuses a native handler; `http` sends an independent request to a named backend. |
| ⑥ | A direct command runs the configured command, environment and argv on the generated server's host. |
| ⑦ → ⑧ → ⑨ | A JSON-RPC command calls the configured upstream. With MCP Relay, the sandbox proxy passes the request through the shared queue and the host server executes it. |
| ⑩ | The MCP Server returns the tool result to the agent. |

<a id="physical-view"></a>
#### 3.2 Physical calls

![MCP command dispatch and file delivery through Relay](assets/mcpfather-command-relay-flow.svg)

The detail view restarts numbering. Calls ②–⑤ show the Relay JSON-RPC exchange. On file output, the MCP Server copies the artifact before ⑥. The agent then fetches the bytes through TFS at ⑦–⑧.

### 4. Native tools from business OpenAPI

The converter reads OpenAPI 2.x and 3.x. The generator emits a handler and an input schema for each selected operation. For example, Jira's `getProject` becomes `GetProject`. The declared server path prefix and operation path determine the request path.

| OpenAPI input | Generated behavior |
|---|---|
| `operationId` and description | Tool name and discovery description |
| HTTP method, server path and operation path | HTTP target below the configured upstream origin |
| Path and query parameters | Bind path arguments and encode query values |
| Request body and file fields | Forward JSON, binary or multipart data as the operation requires |
| Response status and media type | Return MCP text, a tool error or a binary download descriptor |

```yaml
servers:
  - url: 'http://{baseurl}/rest'
paths:
  /api/2/project/{projectIdOrKey}:
    get:
      operationId: getProject
```

With the Jira origin in `upstream.default.endpoint`, `GetProject({"projectIdOrKey":"DEMO","expand":"description"})` produces `GET /rest/api/2/project/DEMO?expand=description`. Credentials are selected from the backend configuration. Generation filters `--includes` and `--excludes` select emitted operations. `native_tools.expose` controls runtime registration.

### 5. Virtual tool definition and execution

A virtual tool defines `name`, `input_schema` and an ordered `pipeline`. Optional `enabled` and `annotations` control registration and discovery metadata. The engine applies schema defaults for omitted inputs and stores each step's result by its `id`. Each step has `kind`, `spec` and optional `require` conditions.

`$input.key` refers to a tool argument, `$project.key` to a previous result and `$row.key` to a loop item. Command args use scalar templates such as `{{.input.key}}`. Each rendered value remains one argv element. The jq node uses gojq to project, filter, group, join, reduce or construct JSON values.

| Kind | Principal fields | Result or effect |
|---|---|---|
| `call` | `tool`, `args`, optional `parse` | Call one registered native tool. `parse: json` decodes its text result. |
| `http` | `upstream`, `method`, `path`, optional `query`, `headers`, `body`, `parse`, `pool`, `retry` | Call a named HTTP backend and expose `body` and `headers` to the pipeline. |
| `jq` | `from`, `vars`, `expr` | Evaluate a JSON transformation. |
| `foreach` | `in`, `as`, `pipeline`, optional `concurrency`, `preserveOrder`, `onMissing` | Run item pipelines with default concurrency four. Preserve input order when requested. `onMissing: skip` yields an empty array when the source cannot resolve to an array. |
| `emit` | `from`, `vars`, optional `expr` | End an item pipeline with its value. |
| `return` | `from`, `vars`, optional `expr` | Finish the top-level pipeline with its MCP result. |
| `command` | `command`, `args`, `mode`, optional `upstream`, `shell`, `env`, `working_dir`, `timeout`, `parse`, `output_mode` | Execute a fixed command and return inline streams or a Relay artifact address. |

This recipe combines a native Jira call, a hypothetical release API, a jq predicate and a small item pipeline. The requirement fails when the published list is empty.

```yaml
upstream:
  default: {endpoint: 'https://jira.example.test'}
  releases: {endpoint: 'https://releases.example.test'}
virtual_tools:
  - name: project_release_summary
    input_schema:
      type: object
      properties: {key: {type: string}}
      required: [key]
    pipeline:
      - id: project
        kind: call
        spec: {tool: GetProject, args: {projectIdOrKey: $input.key}, parse: json}
      - id: releases
        kind: http
        spec: {upstream: releases, method: GET, path: /releases, query: {project: $input.key}, parse: json}
      - id: selected
        kind: jq
        spec: {from: $releases.body, expr: '[.items[] | select(.published)]'}
        require: {nonEmpty: true}
      - id: rows
        kind: foreach
        spec:
          in: $selected
          as: release
          concurrency: 2
          preserveOrder: true
          pipeline:
            - id: row
              kind: jq
              spec: {from: $release, expr: '{version, published_at}'}
            - id: item_result
              kind: emit
              spec: {from: $row}
      - id: result
        kind: return
        spec: {vars: {name: $project.name, rows: $rows}, expr: '{project: $name, releases: $rows}'}
```

### 6. Command use cases and the Relay contract

Use `command` for an operator-approved CLI, such as a read-only diagnostic or log export. `spec.backend` selects a local execution boundary or a command backend delegated to Relay. Omit `spec.mode`. The backend endpoint selects either the file Bridge or the standalone Relay listener. Both receive MCP `tools/call`. Keep the argv template in the virtual tool.

This step reads logs for a Pod selected by an earlier step with ID `pod`. The `command-exec` backend delegates to the `relay-bridge` backend, through its `transport: relay-bridge`. The Bridge endpoint is `http://127.0.0.1:8080/`.

```yaml
id: logs
kind: command
spec:
  backend: command-exec
  shell: bash
  command: kubectl
  args: [logs, 'pod/{{.pod}}', '--namespace=workloads', '--tail=50']
  env: {KUBECONFIG: '$HOME/.kube/config.gke.myproject_automation', KUBE_LOG_LEVEL: '1'}
  timeout: 30s
  output_mode: file
```

MCPFather renders argv before sending. The command ID is independent of the agent's MCP call ID. The config field `output_mode` maps to `params.arguments.output.mode` on the wire.

```json
{
  "jsonrpc": "2.0",
  "id": "cmd-example",
  "method": "tools/call",
  "params": {
    "name": "command-exec__pod_logs",
    "arguments": {
      "shell": "bash",
      "command": "kubectl",
      "args": ["logs", "pod/example-api-0", "--namespace=workloads", "--tail=50"],
      "env": {"KUBECONFIG": "$HOME/.kube/config.gke.myproject_automation", "KUBE_LOG_LEVEL": "1"},
      "timeout": "30s",
      "parse": "text",
      "output": {"mode": "file"}
    }
  }
}
```

The proxy queues the request. The host Relay authorizes the executable and environment, runs the command and sends the response through the proxy.

```json
{
  "jsonrpc": "2.0",
  "id": "cmd-example",
  "result": {
    "content": [],
    "structuredContent": {
      "exit_code": 0,
      "stderr": "",
      "artifact": {
        "host_path": "/host/project/.cache/command.log",
        "vm_path": "/workspace/.cache/artifacts/command.log",
        "line_count": 1,
        "size_bytes": 12,
        "truncated": false
      }
    }
  }
}
```

Inline output includes `stdout`, `stderr` and `exit_code`. MCPFather matches the response ID and requires either `result` or `error`. For example, a Relay timeout can send `{"jsonrpc":"2.0","id":"cmd-example","error":{"code":-32000,"message":"command timed out","data":{"exit_code":-1,"reason":"timeout","stdout":"","stderr":""}}}`.

`timeout` bounds the MCPFather request. The host Relay configures its own execution timeout and project working directory. MCPFather uses `parse` for inline stdout. For the example, Relay may export `MCP_RELAY_COMMAND_ENV_KUBECONFIG` and `MCP_RELAY_COMMAND_ENV_KUBE_LOG_LEVEL` at startup. It expands `$HOME` using its execution account and matches requested environment values against those exports before injection.

### Core request flow

OpenCode, Claude Code and Codex send `tools/call` to MCPFather. A virtual tool can advertise `namespace__tool`, with the public namespace independent of its execution backend. MCPFather validates the input and resolves the command or upstream arguments. Both command and proxy steps select the route with `spec.backend`. A backend delegated to Relay sends another `tools/call` with that backend's namespace prefix. The file Bridge forwards the packet unchanged through the shared mailbox. A network Relay receives the same packet over Streamable HTTP.

Relay Server splits the name at the first configured separator and dispatches it through its backend table. For an upstream, it strips that prefix and uses the remaining name as the MCP tool name. For a relay backend, it strips the prefix and forwards to another Relay. For a command backend, it validates the local execution boundary before invoking the program. The response follows the same path by request ID.

### Namespaces and interoperability

The default separator is `__`. Set `settings.namespace_separator` to `"_"` on MCPFather and match it in `relayer.namespace_separator` at each Relay hop when the route uses single-underscore names. Namespace identifiers cannot contain the configured separator or end in an underscore. Tool suffixes preserve underscores. Each hop consumes its own prefix, so `relay-west__clickhouse__run_query` can terminate as `run_query`. The application sends protocol metadata in `_meta` and keeps endpoint and authentication settings with the operator configuration.

Direct Relay runs as a standard MCP upstream for policy gateways such as fold, agentgateway, or ContextForge. File transport extends the same namespaced MCP call contract across a shared-directory sandbox boundary. A gateway can place the mailbox ingress behind one of its own upstream entries. [Proxy Modes draft §8.2](https://www.ietf.org/archive/id/draft-gaikwad-agent-proxy-modes-00.html#section-8.2) · [MCP SEP-993](https://github.com/modelcontextprotocol/modelcontextprotocol/issues/993) · [fold example](https://docs.fold.run/try-the-demo/)

### 7. TFS file lifecycle

Native binary handlers stream original upstream HTTP download bodies. Relay file output copies from `artifact.vm_path` and keeps the source file. Both write under `tfs/download/<tool>/<mcp_request_id>_<timestamp>.<ext>`. HTTP links use the same relative path with a signature. The native path keeps its existing extension selection from the response filename, URL and media type.

The HTTP address follows `server.tfs.base_uri` or the incoming HTTP request. CLI callers can get a local file URI. Signed downloads are reusable until `server.tfs.clean_job_ttl_seconds` expires (1800 seconds by default); expired files are removed by the cleanup job. Native upload tools can forward a file reference. A named `kind: http` step exposes its response as pipeline data.

### 8. Deployment and observability

Generated projects ship a Dockerfile, Helm chart and `mcpclient.sh`. The server reads YAML, environment overrides and optional projected credentials. Prometheus metrics and optional OpenTelemetry traces cover tool execution. Relay execution requires the commands, approved environment values and files on its host.

<a id="rationale"></a>
## Rationale

| Decision | Reason |
|---|---|
| Separate native handlers and virtual pipelines | Reuse operation contracts and preserve individual native tools. |
| Transform JSON in jq steps | Keep deterministic data work within the generated server. |
| Use TFS for binary files | Stream payloads separately from MCP command envelopes. |
| Resolve Relay through a named upstream | Keep endpoint, credentials and execution policy explicit. |

<a id="backwards-compatibility"></a>
## Backwards Compatibility

Native MCP clients and virtual tools share the same discovery and call interfaces. Existing nested `output` configurations still support explicit local artifact paths. New Relay file recipes can use `output_mode: file`. The loader accepts legacy `upstream` and command step selectors. Matching `backends` entries take precedence. Both Relay peers must support namespaced `tools/call` before using the new wire format. Legacy download IDs and uploads keep their routes.

<a id="reference-implementation"></a>
## Reference Implementation

| Area | Source |
|---|---|
| OpenAPI conversion and emission | [Converter](../../pkg/converter) · [Generator](../../pkg/generator) |
| MCP registration and native handlers | [Server template](../../pkg/generator/templates/server.templ) · [Tool template](../../pkg/generator/templates/tool.templ) |
| Pipeline runtime and schemas | [Engine](../../pkg/generator/mcpvirtual/engine) · [Nodes](../../pkg/generator/mcpvirtual/node) · [DSL schema](../../pkg/generator/skills/virtual-tool-creator/resources/dsl-schema.json) |
| Named upstream, auth and TFS | [Client template](../../pkg/generator/templates/client.templ) · [Runtime config](../../pkg/generator/mcpconfig/types.go) |
| Relay recipes | [GCP](../../pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml) · [Kubernetes](../../pkg/generator/skills/virtual-tool-creator/resources/k8s-basic-diagnosis-example-config.yaml) · [Flink](../../pkg/generator/skills/virtual-tool-creator/resources/k8s-flink-diagnosis-example-config.yaml) |

Live command execution depends on the deployed Relay policy. GCP logging reads require permission on that Relay. The Telegram verifier checks the shipped route including its token placeholder against a fixture. Live credential binding depends on the target deployment.

<a id="security-considerations"></a>
## Security Considerations

- Configure inbound MCP authentication and outbound backend credentials separately.
- Treat command and Relay configuration as operator-owned. Use fixed executable names and validate inputs before passing them as argv. Flink writes and ephemeral Pod attachment require explicit enablement.
- Limit Relay queues and shared artifact paths to trusted participants. File copies are subject to size limits.
- Treat signed TFS URLs as bearer capabilities. Use HTTPS across trust boundaries and set a retention period appropriate for the files.

<a id="test-cases"></a>
## Test Cases

| Verifier | Acceptance |
|---|---|
| Native OpenAPI | Generate and call from six shipped specs; check discovery, path, method, query and backend credential. |
| Historical virtual workflows | Run SonarQube, IQ and Nexus recipes with fixtures and check data transformation and tool results. |
| Relay pipelines | Check generated-server discovery, named routing, executor-side environment and file output. |
| OIDC boundaries | Check inbound token validation and scoped outbound credentials with OIDC fixtures. |
| TFS and native forwarding | Check source bytes, extension, signed paths, repeated downloads, cleanup and upstream metadata. |
| Deployment | Install a generated server image with Helm, mount test credentials in an isolated namespace and fetch a PDF through TFS. |

The [use-case verifiers](../../use-cases/verifiers/README.md) describe local fixtures and deployment checks. `make test-ut` runs the unit suite. `make test-it` runs the CI integration matrix.

<a id="references"></a>
## References

- [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.0.html) · [MCP tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
- [JSON-RPC 2.0](https://www.jsonrpc.org/specification) · [jq manual](https://jqlang.org/manual/)
- [MCPFather README](../../README.md) · [Virtual Tool Creator](../../pkg/generator/skills/virtual-tool-creator/SKILL.md)

## Copyright

This specification follows the repository's [license notice](../../LICENSE).
