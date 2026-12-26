# MCPFather PR #37 会话交接

## 从这里接手

- 仓库为 `flowgent-labs/mcpfather`。TFS 下载的后续改动在 MCPFather worktree 的 `feat-relay-tfs-download` 分支上继续，目标分支是 `main`。
- [PR #37](https://github.com/flowgent-labs/mcpfather/pull/37) 已于 2026-12-20 14:51（北京时间）合并到 `main`，合并提交为 `2b88a5ba`。
- 新会话先运行 `git status --short --branch`、`git log -8 --oneline` 和 `gh pr checks feat-relay-tfs-download --repo flowgent-labs/mcpfather`，以当前磁盘和后续 PR 的状态为准。
- 保留用户已调整的诊断 YAML 文件名、工具前缀、namespace、凭据路径和禁用开关。涉及 Kubernetes 的额外部署验证使用现有 Colima default VM 的独立 namespace。

## 已解决

- [x] `b5af46c2` 恢复 command 节点、测试和 GCP、Kubernetes、Flink、Envoy 诊断示例。原提交误暂存的嵌套 worktree 引用已排除。
- [x] `f348c93c` 在生成的原生工具和命名 HTTP 节点中合并出站 JSON-RPC `tools/call` 的 `params._meta.upstream`，保留已有 metadata、其余请求字段和 MCP 客户端响应格式。
- [x] `565e18ad` 同步用户重命名的 Kubernetes 示例并规范工具前缀。
- [x] `36aa060c` 给 GCP 和 Kubernetes 日志工具增加 workload 及时间参数，保留有用的默认值。
- [x] `a10bc60c` 隔离 Kubernetes CLI 测试替身。CI 的子进程曾重新进入 `TestMain`，把 k3s 探测输出写进 ConfigMap 工具的 `stderr`。现在只有测试替身子进程显式启用本地模式，外层 CI 仍执行完整初始化。
- [x] `a3ff86a2` 增加 `gcp_log_download`、可选 HTTP relay transport、使用 MCP 请求 ID 和环境时区的本地文件命名，以及使用本地 JSON-RPC Relay 替身的生成服务 E2E。
- [x] PR #37 的构建、单元测试、集成测试和产物部署验证已通过。[GitHub Actions 运行记录](https://github.com/flowgent-labs/mcpfather/actions/runs/50587983373)
- [x] 后续分支已实现 TFS 文件复制、保留 Relay 源文件和返回读取提示，并更新中文交接文档。

## 待解决

- [ ] **确认后续 PR 最新提交的完整 CI 结果**。
- [ ] **完成后续 PR 审批**。
- [ ] **验证真实 GCP 日志下载**。使用不再单独限制 `gcloud logging read` 的 Relay Server 版本、具备日志读取权限的 GCP 账号，以及 MCPFather 可读取的共享产物路径。

## 配置和行为

- [GCP 示例](../../../pkg/generator/skills/virtual-tool-creator/resources/gcp-log-query-example-config.yaml) 提供通用查询/下载及固定 `platdev` 集群的变体，后者须指定 `xxx-backend` 或 `xxx-flink-dev`。资源类型、项目、区域、集群、namespace 和最低严重程度均为枚举。Deployment、Pod 和容器名称及标签值以 `^` 开头时使用 RE2，例如 `pod_labels: {app: "^xxx-etl-abcd1234-xx"}`；不支持结构化 `type` 标签筛选。仍可同时传入 `keyword` 和以 `Z` 结尾的 UTC 时间范围。
- [基础诊断示例](../../../pkg/generator/skills/virtual-tool-creator/resources/k8s-basic-diagnosis-example-config.yaml) 使用 `k8s_basic_<resource>_<action>`。Deployment、Pod 和 Service 提供 describe 与 YAML 工具；`k8s_basic_configmap_yaml` 返回完整 ConfigMap YAML。Pod 日志要求 Pod 名或 Deployment 名。DNS exec 使用配置中的探针白名单，distroless Pod 可启用默认禁用的临时容器 DNS 工具。
- [Flink 诊断与生命周期示例](../../../pkg/generator/skills/virtual-tool-creator/resources/k8s-flink-diagnosis-example-config.yaml) 只处理 Application 模式 FlinkDeployment，并保留 Operator 日志诊断。基础和 Flink 模板均提供 `*_describe_for_platdev` 示例。Pod 和 Flink Operator 日志默认取过去 30 分钟、200 行。apply/delete 默认禁用；apply 经 Relay 的 `stdin_base64` 传入经审核的单一 manifest，dry-run 校验后再应用；delete 传资源名。两者都需要受限 kubeconfig 权限。
- 出站原生工具使用 upstream 键 `default`，命名 HTTP 节点使用 `spec.upstream`。现有 REST 请求和 MCP 客户端响应沿用原格式。

GCP、Kubernetes 基础诊断和 Flink 示例均通过 `spec.backend` 选择命令后端。命令后端使用 `transport: relay-bridge`，Bridge 地址配置在 `backends.relay-bridge.endpoint`。示例默认地址是 `http://127.0.0.1:8080/`。Kubernetes CLI、kubeconfig 与 Flink manifest 位于 relay 执行端。`KUBECONFIG` 示例统一使用 `$HOME/.kube/config.gke.myproject_automation`。Relay Server 逐项展开 `env` 的值，与启动环境中带 `MCP_RELAY_COMMAND_ENV_` 前缀的值匹配后注入。部署 GCP 工具时替换 `YOUR_GCP_PROJECT` 并启用 `server.tfs.enabled`。嵌入式调用方可通过 `pipeline.CommandBackendResolver` 和 `pipeline.CommandTransportResolver` 提供命名后端和传输。

可用 `MCP__BACKENDS__RELAY_BRIDGE__ENDPOINT` 覆盖这个命名 endpoint，无需修改 `default`。分段使用双下划线，命名段内的连字符转为单下划线。`args` 只插值，不生成 flag；两端均在执行前校验，Relay 不展开 `args` 内的环境变量。使用 GCP 模板时，Relay Server 只需在 `server.command.allow_commands.bash` 允许 `gcloud`，不需要 Cloud Logging 专用开关。

两种 GCP 工具都使用 `spec.output_mode: file`。Relay 使用默认产物路径和大小上限，proxy 通过 `artifact.vm_path` 返回源文件路径。MCPFather 保留源文件并将副本写到 `tfs/download/<工具名>/<请求 ID>_<时间戳>.<原后缀>`。原生 HTTP 下载使用同一命名规则。查询工具返回含 TFS 地址的产物元数据，下载工具返回 `Please read this result file: <TFS 地址>`。HTTP 地址带有签名，可在 `server.tfs.clean_job_ttl_seconds` 指定的期限内重复下载，默认 1800 秒。地址优先使用 `server.tfs.base_uri`，未配置时从入站 HTTP 请求推导，CLI 调用则返回本地文件 URI。

## 验证记录

- TFS 下载通过 `make test-ut` 和本地集成回归。下载 E2E 用 Relay 替身验证读取提示、TFS URL 与磁盘路径一致、复制内容和后缀与源文件一致、源文件保留和第二次下载返回 404。
- 下载实现提交前已通过 `make test-ut`、三份示例 YAML 的 schema 校验、定向下载 E2E 和 109 项虚拟工具集成回归。下载 E2E 启动生成后的 HTTP MCP 服务，核对实际入站 ID、`TZ=Asia/Kolkata` 对应的 `+05:30`、独立 relay 路径、数字型 `next_cursor`、本地文件内容和源文件删除。
- CI 修复提交 `a10bc60c` 的[全量 GitHub Actions](https://github.com/flowgent-labs/mcpfather/actions/runs/50586823338) 已通过，包括 Integration tests 和 dirty artifact 构建及部署验证。
- 新提交以 PR 最新 head 的实际 checks 为准。失败时可用 `gh run view <run-id> --repo flowgent-labs/mcpfather --log-failed` 读取对应版本的日志。

在 feature worktree 运行本地回归。

```sh
make test-ut
make gen-config-dsl-schema
MCPFATHER_IT_LOCAL_ONLY=1 GOMAXPROCS=2 GOFLAGS=-p=1 go test -v -count=1 -timeout 600s -parallel 1 ./it/ \
  -run '^Test(Scenario_|DSLSchema_|E2E_SonarQube_|E2E_VirtualTool_|E2E_MCP_|E2E_SonatypeIQ_|E2E_NexusFirewall_|E2E_HTTPStep_)'
```

重点代码入口在 [command 节点](../../../pkg/generator/mcpvirtual/node/command.go)、[HTTP command transport](../../../pkg/generator/mcpvirtual/engine/command_http.go)、[本地文件命名](../../../pkg/generator/mcpvirtual/pipeline/command_filename.go)、[生成服务的工具调用 hook](../../../pkg/generator/templates/server.templ) 和 [GCP 集成测试](../../../it/02_virtual_gcp_log_integration_test.go)。
