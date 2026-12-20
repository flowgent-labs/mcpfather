# Use-case verifiers

Run `bash use-cases/verifiers/verify.sh` from the repository root. The local verifier exercises the generated MCP server against HTTP and Relay fixtures. It fails when a selected case is skipped. The fixtures use the checked-in OpenAPI specs and example YAML.

| Contract | Verifier | Acceptance |
|---|---|---|
| Confluence, Jira, SonarQube, Sonatype IQ, Nexus and Telegram | `TestE2E_UseCases_NativeOpenAPI` | Generate a tool from each shipped OpenAPI spec, discover it through MCP, and check the HTTP method, path, query and backend credential on the wire. |
| Historical virtual business flows | `TestE2E_SonarQube_*`, `TestE2E_SonatypeIQ_*`, `TestE2E_NexusFirewall_*` | Run shipped recipes against fixture APIs and assert selected records, transformations and tool results. |
| Virtual tools and named HTTP | `TestScenario_*`, `TestDSLSchema_*`, `TestE2E_VirtualTool_*`, `TestE2E_HTTPStep_*` | Validate configuration and check step data flow, fan-out, defaults, protected credentials, response headers, retry and timeout behavior. |
| Kubernetes and Flink Relay | `TestE2E_UseCases_KubernetesRelay`, `TestScenario_Kubernetes*` and `TestScenario_FlinkLifecycleTools` | Discover configured tools on the generated server. The Relay fixture expands approved environment values and starts a harmless child that records argv and env. Write tools and ephemeral attach stay disabled by default. |
| GCP Relay output and native HTTP downloads | `TestScenario_GCPLogQuery`, `TestE2E_MCP_GCPLogDownload`, `TestE2E_Core_Binary*`, `TestTFS_*` | Check named Relay selection, scoped credentials, output mode, byte identity, filename and extension, signed URL, source retention, one-shot retrieval and cleanup. |
| Upstream routing metadata | `TestE2E_MCP_ToolCallUpstreamMetadata` | Preserve the caller's message fields and attach the selected upstream to outbound `tools/call` requests. |
| Concurrent item failure | [Pipeline race tests](../../pkg/generator/mcpvirtual/node/foreach_test.go) | Check that ordered and unordered fan-out surface an item error without racing the scheduler. Run with `go test -race ./pkg/generator/mcpvirtual/...`. |
| Helm provider and gateway contracts | `TestDeploy_HelmDefaultValues_LintsAndInstalls` | Check the GCP CSI mount and absence of a static Secret, plus Gateway and HTTPRoute wiring, using rendered manifests. Live registration tests require the respective cluster CRDs. |

Run `bash use-cases/verifiers/verify.sh oidc` for inbound and outbound OIDC verification. `MCPFATHER_TEST_KEYCLOAK_IMAGE` selects an architecture-matched mirror image when needed. The test log reports whether the isolated Keycloak fixture became ready or the protocol mock was used.

Run `bash use-cases/verifiers/verify.sh deploy` for the generated-image and Helm E2E verifier. It uses the existing Colima default cluster and a temporary namespace. Provide the builder image through the workspace mirror. The integration test also accepts a compatible local fixture image via `MCPFATHER_TEST_PREBUILT_IMAGE`.

`make test-it` is the repository-wide CI entry point. It also owns the Keycloak and OIDC fixtures and the additional Helm checks. The SonarQube walkthrough documents the separate live-service path. For live Kubernetes, GCP and other business services, execution also depends on the deployed upstream or Relay policy and credentials. [CI workflow](../../.github/workflows/ci.yml) · [SonarQube walkthrough](../E2E-Sonarqube-VirtualTools.md)
