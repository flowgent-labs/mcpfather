# MCPFather 原生工具与虚拟工具架构规范

| 元数据 | 内容 |
|---|---|
| 状态 | Initial |
| 版本 | 1.0 |
| 更新日期 | 2026-12-20 |
| 类型 | Architecture / Interface Specification |
| 范围 | OpenAPI 生成、原生工具、虚拟工具、Relay 与 TFS |
| 对照版本 | [English](Virtual-Tools-Whitepaper.md) |

目录：[Abstract](#abstract) · [Motivation](#motivation) · [Specification](#specification) · [Rationale](#rationale) · [Backwards Compatibility](#backwards-compatibility) · [Reference Implementation](#reference-implementation) · [Security Considerations](#security-considerations) · [Test Cases](#test-cases) · [References](#references)

<a id="abstract"></a>
## Abstract（摘要）

MCPFather 根据业务服务的 OpenAPI 文档生成 Go MCP Server，将单个 API 操作暴露为**原生工具**，将配置定义的工作流暴露为**虚拟工具**。OpenCode、Codex、Claude Code 等客户端通过 `tools/list` 发现两类工具，通过 `tools/call` 调用。

虚拟流水线可以组合原生工具调用、命名 HTTP 请求、JSON 转换、并发迭代和命令执行。JSON-RPC command 节点可以委托 MCP Relay。临时文件系统 TFS 为原生二进制下载和 Relay 产物提供文件地址。

<a id="motivation"></a>
## Motivation（动机）

业务团队已经在 OpenAPI 中维护方法、路径和参数契约。复用这些契约能让生成的工具适配器与业务 API 保持同步。同一生成器可为 Confluence、Jira、SonarQube、Sonatype IQ、Nexus 和 Telegram 选择性地生成工具。

多步业务流程还需要过滤和整理数据。将确定性的编排移入虚拟工具后，服务端保留中间数据，Agent 只需调用一个工具。例如，项目发布摘要可以关联项目元数据和发布列表，并只返回已发布的记录。

<a id="specification"></a>
## Specification（规范）

### 1. 规范用语与运行模式

大写 MUST、MUST NOT、SHOULD、SHOULD NOT 和 MAY 使用 [BCP 14](https://www.rfc-editor.org/rfc/rfc8174.html) 中的含义。两个语言版本使用相同的报文字段名和枚举值。

| 模式 | 入口 | 用途 |
|---|---|---|
| Streamable HTTP | `--transport http`，`/mcp` | 共享服务，可选入口 OIDC，提供 TFS REST 接口 |
| stdio | `--transport stdio` | Agent 启动本地服务会话 |
| CLI | `--transport cli` | 开发者通过终端列出或调用工具 |

### 2. 角色与信任边界

| 角色 | 职责 |
|---|---|
| 业务服务 | 发布 OpenAPI 并执行自身的 API 授权 |
| 生成器 | 筛选操作，生成处理器、运行时辅助代码、部署文件和客户端脚本 |
| 生成的 MCP Server | 注册工具、解析上游配置并执行流水线 |
| Agent | 发现工具并传入参数 |
| MCP Relay Bridge / Server | 通过共享队列传递 JSON-RPC，执行宿主机批准的命令 |
| TFS | 暂存文件，提供有效期内可重复使用的下载地址 |

### 3. 总体拓扑与调用阶段

<a id="logical-view"></a>
#### 3.1 逻辑概览

![MCPFather 生成服务的能力架构](assets/mcpfather-server-capabilities.svg)

| 图中序号 | 调用 |
|---|---|
| ① | Agent 发起标准 MCP JSON-RPC 请求。 |
| ②a → ③ | 原生处理器按 OpenAPI 绑定参数，向业务 API 转发操作请求。 |
| ②b → ④ / ⑤ | 虚拟工具运行流水线。`call` 复用原生处理器；`http` 向命名后端发起独立请求。 |
| ⑥ | direct command 在 MCP Server 所在主机执行配置的程序、环境和 argv。 |
| ⑦ → ⑧ → ⑨ | JSON-RPC command 调用配置的上游。使用 MCP Relay 时，沙箱内 Proxy 经共享队列转交请求，宿主机 Server 执行命令。 |
| ⑩ | MCP Server 将工具结果返回给 Agent。 |

<a id="physical-view"></a>
#### 3.2 物理调用

![MCP 命令经 Relay 转发及文件交付时序](assets/mcpfather-command-relay-flow.svg)

时序图单独编号。②–⑤ 展示 Relay 的 JSON-RPC 交换。文件模式在 ⑥ 返回前由 MCP Server 把产物复制到 TFS，Agent 在 ⑦–⑧ 获取字节。

### 4. 业务 OpenAPI 到原生工具的映射

转换器支持 OpenAPI 2.x 和 3.x。生成器为每个被选中的操作生成处理器和输入 Schema。例如，Jira 的 `getProject` 注册为 `GetProject`。OpenAPI 的 server 路径前缀和 operation 路径共同确定请求路径。

| OpenAPI 输入 | 生成行为 |
|---|---|
| `operationId` 与描述 | 工具名和发现时的说明 |
| HTTP 方法、server 路径和 operation 路径 | 在配置的上游地址基础上构造 HTTP 请求目标 |
| 路径和查询参数 | 绑定路径参数并编码查询值 |
| 请求体和文件字段 | 按操作定义转发 JSON、二进制或 multipart |
| 响应状态及媒体类型 | 返回 MCP 文本、工具错误或二进制下载描述符 |

```yaml
servers:
  - url: 'http://{baseurl}/rest'
paths:
  /api/2/project/{projectIdOrKey}:
    get:
      operationId: getProject
```

当 `upstream.default.endpoint` 配置 Jira 的源站地址时，`GetProject({"projectIdOrKey":"DEMO","expand":"description"})` 对应 `GET /rest/api/2/project/DEMO?expand=description`。上游凭据来自后端配置。生成阶段用 `--includes` 和 `--excludes` 筛选操作，运行阶段用 `native_tools.expose` 控制注册范围。

### 5. 虚拟工具定义与执行

虚拟工具声明 `name`、`input_schema` 和有序 `pipeline`，可用 `enabled` 和 `annotations` 控制注册与发现信息。引擎为缺失的输入填充 Schema 默认值，并按 `id` 保存每个步骤的输出。每个步骤定义 `kind`、`spec`，还可通过 `require` 对结果设置条件。

`$input.key` 访问输入，`$project.key` 访问前序步骤结果，`$row.key` 访问迭代项。命令参数使用 `{{.input.key}}` 等标量模板，替换后的值仍是一个 argv 元素。jq 节点用 gojq 完成 JSON 投影、过滤、分组、连接、聚合和对象构造。

| 节点 | 主要配置 | 功能或结果 |
|---|---|---|
| `call` | `tool`、`args`、可选 `parse` | 调用已注册的原生工具。用 `parse: json` 解码文本结果。 |
| `http` | `upstream`、`method`、`path`，可选 `query`、`headers`、`body`、`parse`、`pool`、`retry` | 请求命名后端，向流水线输出 `body` 和 `headers`。 |
| `jq` | `from`、`vars`、`expr` | 对 JSON 求值与转换。 |
| `foreach` | `in`、`as`、`pipeline`，可选 `concurrency`、`preserveOrder`、`onMissing` | 为每个数组项运行流水线，默认并发四个。需保持顺序时开启 `preserveOrder`。源不存在或无法解析为数组时，`onMissing: skip` 返回空数组。 |
| `emit` | `from`、`vars`、可选 `expr` | 结束单个迭代项的流水线并产生一个值。 |
| `return` | `from`、`vars`、可选 `expr` | 结束顶层流水线并选择 MCP 结果。 |
| `command` | `command`、`args`、`mode`，可选 `upstream`、`shell`、`env`、`working_dir`、`timeout`、`parse`、`output_mode` | 执行固定命令，返回行内输出或 Relay 文件地址。 |

以下示例组合 Jira 原生工具、示例发布 API、jq 过滤和遍历。未找到已发布记录时，`require.nonEmpty` 使流水线报错。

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

### 6. Command 场景与 Relay 契约

`command` 适合调用运维方批准的 CLI，例如只读诊断和日志导出。`spec.backend` 选择本地执行后端或委托给 Relay 的命令后端。委托调用统一发送带命名空间的 MCP `tools/call`，后端地址选择文件 Bridge 或独立 Relay 监听器。步骤省略 `spec.mode`。

以下步骤读取前序 `pod` 步骤选中的 Pod。命令后端使用 `transport: relay-bridge`，Bridge 地址配置在 `backends.relay-bridge.endpoint`。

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

MCPFather 先渲染 argv。命令 ID 独立于 Agent 发起的 MCP 请求 ID。配置的 `output_mode` 在 Relay 报文里仍对应 `params.arguments.output.mode`。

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

Proxy 将请求入队。宿主机 Relay 校验程序和环境变量，执行命令，再经 Proxy 返回相同 ID 的响应。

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

行内响应包含 `stdout`、`stderr` 和 `exit_code`。MCPFather 核对响应 ID，并要求 `result` 或 `error` 二者择一。超时响应示例为 `{"jsonrpc":"2.0","id":"cmd-example","error":{"code":-32000,"message":"command timed out","data":{"exit_code":-1,"reason":"timeout","stdout":"","stderr":""}}}`。

`timeout` 限制 MCPFather 等待请求的时间。宿主机 Relay 自行配置进程超时和项目工作目录，MCPFather 使用 `parse` 处理行内 stdout。示例中的 Relay 可在启动环境导出 `MCP_RELAY_COMMAND_ENV_KUBECONFIG` 和 `MCP_RELAY_COMMAND_ENV_KUBE_LOG_LEVEL`。Relay 用执行账户展开 `$HOME`，将请求值与导出的值匹配后再注入。

### 7. TFS 文件生命周期

原生下载处理器流式写入原始 HTTP 下载内容。Relay 文件模式从 `artifact.vm_path` 复制文件并保留源文件。两种路径都写入 `tfs/download/<工具名>/<MCP 请求 ID>_<时间戳>.<后缀>`。HTTP 下载地址使用同一个相对路径并携带签名。原生下载沿用现有的响应文件名、URL 和媒体类型后缀判定。

HTTP 地址依据 `server.tfs.base_uri` 或入站 HTTP 请求生成。CLI 可得到本地文件 URI。签名地址可在 `server.tfs.clean_job_ttl_seconds` 指定的期限内重复下载，默认 1800 秒；清理任务删除过期文件。原生上传工具可将文件引用转发为二进制或 multipart。命名 `kind: http` 节点向流水线提供其响应数据。

### 8. 部署与可观测性

生成工程包含 Dockerfile、Helm chart 和 `mcpclient.sh`。服务端读取 YAML、环境覆盖与可选的投影凭据文件。Prometheus 指标和可选的 OpenTelemetry tracing 覆盖工具执行。执行 Relay 命令的宿主机需准备程序、获批环境变量和所需文件。

<a id="rationale"></a>
## Rationale（设计理由）

| 决策 | 理由 |
|---|---|
| 原生处理器与流水线分工 | 保留单项 API 契约，并在 `call` 节点中复用。 |
| 用 jq 处理 JSON | 将确定性数据变换放在消费结果的服务端。 |
| 用 TFS 传输二进制文件 | 支持流式下载，减少 MCP 命令报文携带的大对象。 |
| 用命名上游选择 Relay | 显式指定地址、凭据和执行策略边界。 |

<a id="backwards-compatibility"></a>
## Backwards Compatibility（向后兼容）

原生和虚拟工具继续共用 MCP 发现与调用接口。已有的嵌套 `output` 配置仍支持显式本地产物路径。新的 Relay 文件示例可使用 `output_mode: file`。旧 Relay 专用地址可移到 `upstream.<name>.endpoint`，并为相应 command 节点设置 `spec.upstream`。历史下载 ID 和上传路径沿用原接口。

<a id="reference-implementation"></a>
## Reference Implementation（参考实现与差距审查）

| 模块 | 路径 |
|---|---|
| OpenAPI 转换与生成 | [Converter](../../pkg/converter) · [Generator](../../pkg/generator) |
| MCP 注册与原生工具 | [Server 模板](../../pkg/generator/templates/server.templ) · [Tool 模板](../../pkg/generator/templates/tool.templ) |
| 流水线与 Schema | [执行引擎](../../pkg/generator/mcpvirtual/engine) · [节点](../../pkg/generator/mcpvirtual/node) · [DSL Schema](../../pkg/generator/skills/virtual-tool-creator/resources/dsl-schema.json) |
| 命名上游、认证和 TFS | [Client 模板](../../pkg/generator/templates/client.templ) · [运行时配置](../../pkg/generator/mcpconfig/types.go) |
| Relay 示例 | [GCP](../../pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml) · [Kubernetes](../../pkg/generator/skills/virtual-tool-creator/resources/k8s-basic-diagnosis-example-config.yaml) · [Flink](../../pkg/generator/skills/virtual-tool-creator/resources/k8s-flink-diagnosis-example-config.yaml) |

真实 command 执行取决于部署的 Relay 策略。GCP 日志读取需要 Relay 授权。Telegram verifier 基于替身验证所附 OpenAPI 中含 token 占位符的路由，真实凭据绑定取决于目标部署。

<a id="security-considerations"></a>
## Security Considerations（安全考虑）

- 分别配置入口 MCP 身份和出站业务凭据。生成服务使用所选后端的凭据转发请求。
- command 配置和 Relay 启动环境由运维方控制。使用固定程序名、先验证输入、按独立 argv 元素传入参数。Flink 写操作和临时容器 attach 需显式启用。
- 限定 Relay 队列和共享产物路径的访问范围。文件复制受大小限制。
- 按访问凭据保护已签名的 TFS 地址。跨信任边界使用 HTTPS，并按文件用途配置过期时间。

<a id="test-cases"></a>
## Test Cases（符合性验收）

| Verifier | 验收内容 |
|---|---|
| 原生 OpenAPI | 六份随附规格生成可发现的工具，并验证真实发出的 HTTP 方法、路径、查询和上游凭据。 |
| 历史虚拟工具 | 用 SonarQube、IQ 和 Nexus 替身验证查询、jq 转换与工具返回。 |
| Relay 流水线 | 验证生成服务的工具发现、命名路由、执行端环境展开和文件输出。 |
| 入口与出站 OIDC | 用 OIDC 测试提供方验证入口令牌检查和出站凭据隔离。 |
| HTTP 与 TFS | 验证源文件内容、后缀、签名地址、重复下载、清理及出站 MCP metadata。 |
| 部署 | 通过 Helm 安装生成服务的镜像，在隔离 namespace 挂载测试凭据，并经 TFS 下载获准的上游 PDF。 |

[用例验证入口](../../use-cases/verifiers/README.md) 分别说明本地替身、部署验证和真实服务验证。`make test-ut` 运行单测，`make test-it` 运行 CI 集成矩阵。

<a id="references"></a>
## References（参考资料）

- [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.0.html) · [MCP Tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
- [JSON-RPC 2.0](https://www.jsonrpc.org/specification) · [jq 手册](https://jqlang.org/manual/)
- [MCPFather README](../../README.md) · [Virtual Tool Creator](../../pkg/generator/skills/virtual-tool-creator/SKILL.md)

## Copyright（版权）

本规范遵循本仓库的 [许可说明](../../LICENSE)。
