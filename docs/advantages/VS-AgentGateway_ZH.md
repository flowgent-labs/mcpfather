# MCPFather 与 MCP Relay 对比 AgentGateway

[English](VS-AgentGateway.md)

AgentGateway 的覆盖范围更广，面向 LLM、MCP、A2A 和通用服务流量。MCPFather 与 MCP Relay 深入业务 MCP 工具的生成、执行编排和跨沙箱调用。AgentGateway 可以聚合 MCPFather 生成的服务。要替换已有业务工具，调用步骤、数据依赖和输出契约仍需由其他组件实现。 [AgentGateway 概览](https://agentgateway.dev/docs/standalone/latest/) · [MCPFather 架构](../architecture/Virtual-Tools-Whitepaper.md)

本对比以 2026-12-23 查阅的 AgentGateway Standalone 1.8 官方文档和公开实现为准。MCPFather 与 MCP Relay 列描述现有 Go 实现。MCPBroker 是相邻 `mcp-broker` 仓库中正在整合的 Rust 项目，迁移时应以其分支的实际配置和功能为准。

| 能力 | AgentGateway | MCPFather + MCP Relay |
| --- | --- | --- |
| MCP 联邦 | Virtual MCP 聚合多个 target，支持 CEL 条件选择 target，以及配置何时给工具名加前缀。 [Virtual MCP](https://agentgateway.dev/docs/standalone/latest/integrations/mcp/servers/virtual/#tool-name-prefixing) | Relay 从 `backends` 聚合 MCP 和下一跳 Relay。每跳消费一层命名空间，保留后续工具名。 [报文流转](../architecture/Virtual-Tools-Whitepaper.md#core-request-flow) |
| 命名空间分隔符 | 当前工具名实现使用单下划线，例如 `everything_echo`，target 名不可含下划线。`prefixMode` 控制何时加前缀。 [工具名源码](https://github.com/agentgateway/agentgateway/blob/main/crates/agentgateway/src/mcp/handler.rs) · [前缀模式](https://agentgateway.dev/docs/standalone/latest/integrations/mcp/servers/virtual/#tool-name-prefixing) | 默认 `__`，遵循 IETF Internet-Draft 中的分隔符约定。可将 `settings.namespace_separator` 设为 `"_"`，对齐使用单下划线的对端。 [命名空间配置](../../README.md#namespaces-on-forwarded-mcp-calls) · [IETF 草案第 8.2 节](https://www.ietf.org/archive/id/draft-gaikwad-agent-proxy-modes-00.html#section-8.2) |
| 跨边界文件传输 | 支持网络 MCP、local stdio 和 forward proxy。公开后端配置未列出通过共享目录交换 MCP 请求与响应的模式。 [后端类型](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/backends/) | Relay Proxy 和 Relay Server 通过共享目录交换完整报文。沙箱可以共享文件且无法拨通上游网络时仍可调用。队列保留恢复偏移，并支持认证加密。 [Relay 架构](https://github.com/flowgent-labs/mcp-relay/blob/main/docs/architecture/MCP-Relay-Whitepaper.md) |
| 宿主机 CLI | stdio target 启动的是实现 MCP 协议的子进程。普通 CLI 可以通过 MCP wrapper 接入。 [MCP 服务类型](https://agentgateway.dev/docs/standalone/latest/integrations/mcp/servers/) | `kind: command` 可直接运行已批准的 `gcloud`、`kubectl` 等程序。vtool 固定 argv 模板，宿主机校验命令、flags 和环境，文件产物可经 TFS 签名下载。 [命令节点](../../README.md#command-steps) |
| OpenAPI 转 MCP | 运行时 OpenAPI target 直接把 API 操作暴露为 MCP 工具。 [OpenAPI target](https://agentgateway.dev/docs/standalone/latest/integrations/mcp/servers/openapi/) | 从 OpenAPI 生成独立 MCP 服务。原生 API 工具可以和其他后端调用一起成为 vtool 的步骤。 [原生与虚拟工具](../architecture/Virtual-Tools-Whitepaper.md#4-native-tools-from-business-openapi) |
| 字段改写与多步编排 | CEL 可拒绝请求，也能改写 MCP 的参数或结果。多个 processor 可以依次运行，并可接入外部 ExtMCP processor。这些能力作用于选定 target 周围的单次调用。所查阅的配置未列出可定义多次依赖调用并合并结果的内置工具流水线。 [MCP processors](https://agentgateway.dev/docs/standalone/latest/documentation/mcp/guardrails/processors/) | `virtual_tools` 把工作流定义为一个工具。后续步骤可绑定输入或前序结果中的字段，用有限并发的 `foreach` 发起多次请求，以 `jq` 转换结果并做校验，最后组装成一次返回。 [虚拟工具执行](../architecture/Virtual-Tools-Whitepaper.md#5-virtual-tool-definition-and-execution) |
| 授权 | CEL 支持按 MCP 操作和工具授权，对工具列表做可见性过滤。 [MCP 授权](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/security/authorization/mcp-authz/) | MCPFather 支持入口 OIDC 和 vtool 入参校验，Relay 权限约束宿主机命令执行。这些控制作用于不同边界，可叠加外层网关的身份与逐工具授权。 [角色与信任边界](../architecture/Virtual-Tools-Whitepaper.md#2-roles-and-trust-boundaries) |
| 可观测性 | 提供 MCP 指标和 OTLP trace。 [MCP 可观测性](https://agentgateway.dev/docs/standalone/latest/documentation/mcp/mcp-observability/) | 生成服务支持工具调用指标和可选 OpenTelemetry tracing。Relay 记录队列、转发和命令执行结果。 [部署与可观测性](../architecture/Virtual-Tools-Whitepaper.md#8-deployment-and-observability) |
| LLM 与 A2A 流量 | 与 MCP、普通 HTTP 一起作为网关的原生场景。 [AgentGateway 概览](https://agentgateway.dev/docs/standalone/latest/) | 专注 MCP 工具构建、执行编排和中继。LLM 模型入口和 A2A 流量可由独立网关承担。 [MCPFather 架构](../architecture/Virtual-Tools-Whitepaper.md) |

## 实际差异

- 一次 SonarQube 诊断可以分页查询 issue、覆盖率和重复代码，按字段聚合并返回一个结果。分页、步骤依赖和输出字段都属于工具本身的契约。 [SonarQube 流水线](../../pkg/generator/skills/virtual-tool-creator/resources/sonarqube-example-config.yaml)
- 一个沙箱内的 Cloud Logging 工具可以构造有边界的查询，把受控的 CLI 调用交给可访问 GCP 的宿主机，再给 Agent 返回签名下载地址。宿主机继续持有命令权限。 [Cloud Logging 流水线](../../pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml)

可以把 AgentGateway 放在外层做身份、工具可见性、限流与 LLM/A2A 入口，把业务工具交给 MCPFather 与 MCP Relay。AgentGateway 可以加自己的外层前缀，并保留 MCPFather 的工具名作为后缀，内部链路因此仍可使用 `__`。如果 MCPFather 与 Relay 需要在同一链路上共同使用单下划线约定，两端都设为 `_`。目前实现采用的分隔符不同，引用的 IETF 文档仍是草案，SEP-993 也是提案。 [IETF 草案第 8.2 节](https://www.ietf.org/archive/id/draft-gaikwad-agent-proxy-modes-00.html#section-8.2) · [MCP SEP-993](https://github.com/modelcontextprotocol/modelcontextprotocol/issues/993)
