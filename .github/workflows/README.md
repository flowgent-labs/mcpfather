# CI and release

| Event | Workflow | Result |
| --- | --- | --- |
| PR opened, updated, or reopened against `main` | `ci.yml` | Build, unit tests, and integration tests. Same-repository PRs also publish and test dirty artifacts. |
| Scheduled or manual check | `ci.yml` | Build and regression tests. No preview publication. |
| PR merged into `main` with a `feat:`, `fix:`, or `refactor:` title | `release.yml` | Promote the successful PR's artifacts to GHCR and publish a GitHub Release. Conventional scopes such as `feat(helm):` are supported. |

## Dirty artifacts

Each same-repository PR attempt builds two Linux images for `amd64` and `arm64`: the `mcpfather` generator and the `mcpfather-example` MCP server generated from the integration OpenAPI fixture. The example server has a matching Helm chart at `oci://ghcr.io/flowgent-labs/charts/mcpfather-example`.

Preview image tags use `dirty-pr<PR>-<head8>-<run>.<attempt>`. The packaged chart uses a SemVer prerelease suffix and defaults to that preview server image. CI runs the generator image and deploys the exact packaged chart and server image for the authenticated PDF E2E before publishing the chart. The successful run retains the chart and provenance manifest for 30 days. The manifest binds the PR head, tested Git tree, both image digests, and the chart checksum. Fork PRs run the regression suite with read-only permissions. For release promotion, use a maintainer-reviewed branch in this repository so CI can publish its dirty artifacts.

## Promotion

Merge only after CI succeeds. Keep the PR current with `main` to reuse its tested artifacts. If no matching successful PR CI run is found or the merged tree differs from the preview, release runs the same build, regression, and deployed-chart tests against the exact merge commit before promotion. Invalid provenance or chart checksums fail instead of falling back. Release promotes only verified image digests and republishes the tested chart with the release version. The GitHub Release includes the chart `.tgz` and cross-platform CLI binaries. Existing preview tags are retained for inspection.

`refactor:` bumps major, `feat:` bumps minor, and `fix:` bumps patch. Releases are queued and use the merge commit. A push to `main` alone does not publish a release.

## Missing checks

Check the workflow's GitHub Actions state. A workflow disabled for inactivity can be enabled with `gh workflow enable ci.yml`. Then push a PR update to run CI for that PR, or use **Run workflow** for a tests-only run.
