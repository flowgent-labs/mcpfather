package tests

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpconfig"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Deploy integration tests
//
// These tests verify end-to-end deployment of a generated MCP server:
//   1. Generate project from OpenAPI spec
//   2. Build Docker image from generated Dockerfile
//   3. Create k8s Secret via kubectl
//   4. Deploy via Helm (with --set overrides for local image)
//   5. Port-forward to the pod
//   6. Call tools via mcpclient.sh / MCP HTTP
//   7. Validate 401 auth behaviour
//   8. Validate virtual tools results
//
// Prerequisites: kubectl, helm, docker (or a local container runtime).
// The test skips if these are not available.
//
// Cluster detection:
//   - k3s:           imports image via "k3s ctr images import"
//   - containerd:    imports image via "ctr" or "crictl"
//   - orbstack:      imports image via "orb" CLI (macOS)
//   - remote:        requires MCPFATHER_TEST_IMAGE_REPO env var; image is
//                    pushed after build and helm uses that repo.
// ---------------------------------------------------------------------------

// deployKubectl holds the kubectl invocation prefix (e.g. {"kubectl"}).
var deployKubectl []string

// kubectlCmd builds an exec.Cmd for kubectl, respecting the deployKubectl prefix.
func kubectlCmd(args ...string) *exec.Cmd {
	a := append(append([]string{}, deployKubectl...), args...)
	return exec.Command(a[0], a[1:]...)
}

// clusterType describes how the test should make the image available to k8s.
type clusterType int

const (
	clusterUnknown clusterType = iota
	clusterK3s
	clusterContainerd
	clusterDocker
	clusterRemote
)

// detectCluster determines the k8s cluster type and returns the image
// repository prefix that should be used in Helm values.
func detectCluster(t *testing.T) (clusterType, string) {
	t.Helper()

	// 1 — user explicitly set a remote repo
	if repo := os.Getenv("MCPFATHER_TEST_IMAGE_REPO"); repo != "" {
		t.Logf("MCPFATHER_TEST_IMAGE_REPO=%s → treating cluster as remote", repo)
		return clusterRemote, repo
	}

	// 2 — orbstack (macOS)
	if _, err := exec.LookPath("orb"); err == nil {
		// Double-check orbstack is actually running
		if out, err := exec.Command("orb", "info", "--format", "{{.Version}}").CombinedOutput(); err == nil {
			t.Logf("orbstack detected: %s", strings.TrimSpace(string(out)))
			return clusterDocker, ""
		}
	}

	if out, err := kubectlCmd("get", "nodes", "-o", "jsonpath={.items[*].status.nodeInfo.containerRuntimeVersion}").Output(); err == nil {
		runtimes := strings.Fields(string(out))
		if len(runtimes) == 1 && strings.HasPrefix(runtimes[0], "docker://") {
			t.Log("Single-node Docker-backed cluster detected")
			return clusterDocker, ""
		}
	}

	// 3 — k3s
	if k3sBin, err := exec.LookPath("k3s"); err == nil {
		if out, err := exec.Command(k3sBin, "--version").CombinedOutput(); err == nil {
			t.Logf("k3s detected: %s", strings.TrimSpace(string(out)))
			return clusterK3s, ""
		}
	}

	// 4 — standard containerd (kubeadm / cri-o / rancher)
	//    Check for ctr or crictl
	if ctr, err := exec.LookPath("ctr"); err == nil {
		t.Logf("containerd (ctr) detected at %s", ctr)
		return clusterContainerd, ""
	}
	if crictl, err := exec.LookPath("crictl"); err == nil {
		t.Logf("containerd/cri-o (crictl) detected at %s", crictl)
		return clusterContainerd, ""
	}

	// 5 — no local tooling and no remote repo configured; cannot make image
	// available to the cluster. This is a hard prerequisite — skipping would
	// silently hide deploy regressions from developers who expect E2E coverage.
	t.Fatalf("Cannot determine local cluster type and MCPFATHER_TEST_IMAGE_REPO is not set.\n" +
		"Set MCPFATHER_TEST_IMAGE_REPO=<registry>/<repo> for remote clusters, or install k3s/ctr/crictl/orb.")
	return clusterUnknown, "" // unreachable
}

// deployPrereqsOK checks that kubectl, helm, and docker are available and a
// Kubernetes cluster is reachable via ~/.kube/config (or KUBECONFIG).
func deployPrereqsOK(t *testing.T) (_kubectl, helm, docker string) {
	t.Helper()
	configureK3sKubeconfigFallback()
	unavailable := t.Skipf
	if os.Getenv("MCPFATHER_TEST_REQUIRE_DEPLOY") == "1" {
		unavailable = t.Fatalf
	}

	kubectlPath, err := exec.LookPath("kubectl")
	if err != nil {
		unavailable("kubectl not found in PATH")
	}
	helm, err = exec.LookPath("helm")
	if err != nil {
		unavailable("helm not found in PATH")
	}
	docker, err = exec.LookPath("docker")
	if err != nil {
		unavailable("docker not found in PATH")
	}

	// Check cluster connectivity via default kubeconfig (~/.kube/config).
	cmd := exec.Command(kubectlPath, "cluster-info")
	out, err := cmd.CombinedOutput()
	if err == nil {
		deployKubectl = []string{kubectlPath}
		return kubectlPath, helm, docker
	}

	// kubectl can't reach the cluster. Give actionable advice.
	errStr := strings.TrimSpace(string(out))
	k3sCfg := "/etc/rancher/k3s/k3s.yaml"
	if _, statErr := os.Stat(k3sCfg); statErr == nil {
		home, _ := os.UserHomeDir()
		unavailable("k3s kubeconfig found at %s but not accessible.\n"+
			"Fix:  mkdir -p %s/.kube && sudo cp %s %s/.kube/config && chmod 600 %s/.kube/config\n"+
			"(kubectl error was: %v\n%s)",
			k3sCfg, home, k3sCfg, home, home, err, errStr)
	}

	unavailable("kubectl cannot reach cluster: %v\n%s\n"+
		"Ensure a Kubernetes cluster is running and kubectl is configured correctly.\n"+
		"Check:  kubectl cluster-info  and  ls -la ~/.kube/config",
		err, out)
	return
}

// configureK3sKubeconfigFallback keeps kubectl and Helm on the same cluster.
// A kubectl binary provided by k3s can reach the local cluster even when the
// default kubeconfig is absent or empty, while Helm cannot. Respect any
// explicit or non-empty user kubeconfig before falling back to k3s.
func configureK3sKubeconfigFallback() {
	defaultConfig := ""
	home, err := os.UserHomeDir()
	if err == nil {
		defaultConfig = filepath.Join(home, ".kube", "config")
	}
	configureKubeconfigFallback(defaultConfig, "/etc/rancher/k3s/k3s.yaml")
}

func configureKubeconfigFallback(defaultConfig, fallbackConfig string) {
	if os.Getenv("KUBECONFIG") != "" {
		return
	}
	if defaultConfig != "" {
		if info, err := os.Stat(defaultConfig); err == nil && info.Size() > 0 {
			return
		}
	}
	if info, err := os.Stat(fallbackConfig); err == nil && info.Size() > 0 {
		_ = os.Setenv("KUBECONFIG", fallbackConfig)
	}
}

func TestConfig_KubeconfigFallback(t *testing.T) {
	t.Run("explicit config wins", func(t *testing.T) {
		t.Setenv("KUBECONFIG", "/explicit/config")
		configureKubeconfigFallback("", "/fallback/config")
		if got := os.Getenv("KUBECONFIG"); got != "/explicit/config" {
			t.Fatalf("KUBECONFIG = %q, want explicit config", got)
		}
	})

	t.Run("non-empty default config wins", func(t *testing.T) {
		t.Setenv("KUBECONFIG", "")
		defaultConfig := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(defaultConfig, []byte("default"), 0600); err != nil {
			t.Fatal(err)
		}
		fallbackConfig := filepath.Join(t.TempDir(), "k3s.yaml")
		if err := os.WriteFile(fallbackConfig, []byte("fallback"), 0600); err != nil {
			t.Fatal(err)
		}
		configureKubeconfigFallback(defaultConfig, fallbackConfig)
		if got := os.Getenv("KUBECONFIG"); got != "" {
			t.Fatalf("KUBECONFIG = %q, want default config discovery", got)
		}
	})

	for _, tt := range []struct {
		name          string
		createDefault bool
	}{
		{name: "missing default"},
		{name: "empty default", createDefault: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBECONFIG", "")
			defaultConfig := filepath.Join(t.TempDir(), "config")
			if tt.createDefault {
				if err := os.WriteFile(defaultConfig, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			fallbackConfig := filepath.Join(t.TempDir(), "k3s.yaml")
			if err := os.WriteFile(fallbackConfig, []byte("fallback"), 0600); err != nil {
				t.Fatal(err)
			}
			configureKubeconfigFallback(defaultConfig, fallbackConfig)
			if got := os.Getenv("KUBECONFIG"); got != fallbackConfig {
				t.Fatalf("KUBECONFIG = %q, want %q", got, fallbackConfig)
			}
		})
	}
}

// deployNamespace creates a unique test namespace and returns its name.
func deployNamespace(t *testing.T, kubectl string) string {
	t.Helper()
	ns := fmt.Sprintf("mcpfather-deploy-test-%d", time.Now().UnixNano())

	cmd := kubectlCmd("create", "namespace", ns)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create namespace %s: %v\n%s", ns, err, out)
	}
	t.Cleanup(func() {
		kubectlCmd("delete", "namespace", ns, "--ignore-not-found", "--timeout=60s").Run()
	})
	return ns
}

// deployBuildImage builds a docker image for the generated project and returns
// the image tag.
func deployBuildImage(t *testing.T, docker, projectDir string) string {
	t.Helper()
	if image := os.Getenv("MCPFATHER_TEST_PREBUILT_IMAGE"); image != "" {
		t.Logf("Using prebuilt test image: %s", image)
		return image
	}
	binName := filepath.Base(projectDir)
	imageTag := fmt.Sprintf("%s:test", binName)

	dockerfile := filepath.Join(projectDir, "deploy", "docker", "Dockerfile")
	if _, err := os.Stat(dockerfile); os.IsNotExist(err) {
		t.Fatalf("Dockerfile not found at %s", dockerfile)
	}

	buildArgs := []string{"build", "--network", "host", "-t", imageTag, "-f", dockerfile}
	if image := os.Getenv("MCPFATHER_TEST_GO_BUILDER_IMAGE"); image != "" {
		buildArgs = append(buildArgs, "--build-arg", "GO_BUILDER_IMAGE="+image)
	}
	if proxyURL, _ := testProxyEnv(t); proxyURL != "" {
		for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
			buildArgs = append(buildArgs, "--build-arg", key+"="+proxyURL)
		}
	} else {
		// No explicit HTTP(S) proxy: optionally route Go module traffic through
		// GOPROXY, primarily for GFW environments. Proxy and GOPROXY are kept
		// mutually exclusive to match how developers run the integration tests.
		goProxy := os.Getenv("GOPROXY")
		if goProxy == "" && os.Getenv("IN_CN_GFW") == "true" {
			goProxy = "https://goproxy.cn,direct"
		}
		if goProxy != "" {
			goNoSumDB := os.Getenv("GONOSUMDB")
			if goNoSumDB == "" {
				goNoSumDB = "*"
			}
			buildArgs = append(buildArgs,
				"--build-arg", "GOPROXY="+goProxy,
				"--build-arg", "GONOSUMDB="+goNoSumDB,
			)
		}
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if val := os.Getenv(key); val != "" {
			buildArgs = append(buildArgs, "--build-arg", key+"="+val)
		}
	}
	buildArgs = append(buildArgs, projectDir)
	cmd := exec.Command(docker, buildArgs...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker build failed: %v\n%s", err, out)
	}
	t.Logf("Docker image built: %s", imageTag)

	t.Cleanup(func() {
		exec.Command(docker, "rmi", "-f", imageTag).Run()
	})
	return imageTag
}

// deployMakeImageAvailable ensures the locally-built image is usable by the
// cluster. It returns the image repository:tag string that should be passed to
// --set image.repository= and --set image.tag= in Helm.
func deployMakeImageAvailable(t *testing.T, docker, imageTag string, ct clusterType, remoteRepo string) (repo, tag string) {
	t.Helper()

	// Parse imageTag "name:tag"
	separator := strings.LastIndexByte(imageTag, ':')
	if separator <= strings.LastIndexByte(imageTag, '/') || separator == len(imageTag)-1 {
		t.Fatalf("test image must include a tag: %s", imageTag)
	}
	name, ver := imageTag[:separator], imageTag[separator+1:]

	switch ct {

	case clusterK3s:
		// Re-tag the image as localhost/<name>:<ver> so that the
		// saved tar carries the correct reference. Otherwise
		// docker save produces docker.io/library/<name>:<ver>
		// and k3s containerd won't find localhost/<name>:<ver>.
		localTag := fmt.Sprintf("localhost/%s:%s", name, ver)
		exec.Command(docker, "tag", imageTag, localTag).Run()
		tarPath := filepath.Join(t.TempDir(), "image.tar")
		saveCmd := exec.Command(docker, "save", "-o", tarPath, localTag)
		if out, err := saveCmd.CombinedOutput(); err != nil {
			t.Fatalf("docker save for k3s: %v\n%s", err, out)
		}
		k3sBin, _ := exec.LookPath("k3s")
		importCmd := exec.Command("sudo", k3sBin, "ctr", "images", "import", tarPath)
		if out, err := importCmd.CombinedOutput(); err != nil {
			t.Fatalf("k3s ctr images import: %v\n%s", err, out)
		}
		exec.Command(docker, "rmi", "-f", localTag).Run()
		t.Logf("Loaded image into k3s cluster")
		return fmt.Sprintf("localhost/%s", name), ver

	case clusterContainerd:
		tarPath := filepath.Join(t.TempDir(), "image.tar")
		saveCmd := exec.Command(docker, "save", "-o", tarPath, imageTag)
		if out, err := saveCmd.CombinedOutput(); err != nil {
			t.Fatalf("docker save for containerd: %v\n%s", err, out)
		}
		// Try ctr first, then crictl
		if ctr, err := exec.LookPath("ctr"); err == nil {
			importCmd := exec.Command("sudo", ctr, "images", "import", tarPath)
			if out, err := importCmd.CombinedOutput(); err != nil {
				t.Fatalf("ctr images import: %v\n%s", err, out)
			}
		} else if crictl, err := exec.LookPath("crictl"); err == nil {
			importCmd := exec.Command("sudo", crictl, "images", "import", tarPath)
			if out, err := importCmd.CombinedOutput(); err != nil {
				t.Fatalf("crictl images import: %v\n%s", err, out)
			}
		}
		t.Logf("Loaded image into containerd cluster")
		return fmt.Sprintf("docker.io/library/%s", name), ver

	case clusterDocker:
		return name, ver

	case clusterRemote:
		if remoteRepo == "" {
			t.Fatal("remoteRepo is empty for remote cluster — set MCPFATHER_TEST_IMAGE_REPO")
		}
		remoteTag := fmt.Sprintf("%s/%s:%s", remoteRepo, name, ver)
		tagCmd := exec.Command(docker, "tag", imageTag, remoteTag)
		if out, err := tagCmd.CombinedOutput(); err != nil {
			t.Fatalf("docker tag %s → %s: %v\n%s", imageTag, remoteTag, err, out)
		}
		pushCmd := exec.Command(docker, "push", remoteTag)
		if out, err := pushCmd.CombinedOutput(); err != nil {
			t.Fatalf("docker push %s: %v\n%s", remoteTag, err, out)
		}
		t.Logf("Pushed image %s to remote registry", remoteTag)
		t.Cleanup(func() {
			exec.Command(docker, "rmi", "-f", remoteTag).Run()
		})
		return fmt.Sprintf("%s/%s", remoteRepo, name), ver

	default:
		t.Fatalf("unknown cluster type — cannot make image available")
		return "", "" // unreachable
	}
}

func bootstrapKubernetesSecret(t *testing.T, chartDir, ns, payload string) {
	t.Helper()
	dir := t.TempDir()
	credentials := filepath.Join(dir, "credentials.env")
	if err := os.WriteFile(credentials, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(chartDir, "bootstrap", "secret-setup.sh"),
		"kubernetes", "--env-file", credentials, "--namespace", ns)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	manifest, err := cmd.Output()
	if err != nil {
		t.Fatalf("bootstrap Kubernetes credentials: %v\n%s", err, stderr.String())
	}
	apply := kubectlCmd("apply", "--server-side", "--field-manager=mcp-secret-bootstrap", "-f", "-")
	apply.Stdin = bytes.NewReader(manifest)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply Kubernetes credentials: %v\n%s", err, out)
	}
}

// waitForPodReady blocks until a pod matching app.kubernetes.io/name=name
// is Ready, or times out.
func waitForPodReady(t *testing.T, kubectl, ns, name string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, _ := kubectlCmd("get", "pods", "-n", ns,
			"-l", fmt.Sprintf("app.kubernetes.io/name=%s", name),
			"-o", "jsonpath={.items[0].status.phase}",
		).CombinedOutput()
		s := strings.TrimSpace(string(out))
		if s == "Running" {
			t.Logf("Pod ready: %s", name)
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("pod %s/%s did not become Ready within %v", ns, name, timeout)
}

// deployPortForward sets up kubectl port-forward and returns the local port.
func deployPortForward(t *testing.T, kubectl, ns, k8sName string, remotePort int) (localPort int, cancel func()) {
	t.Helper()

	cmd := kubectlCmd("get", "pods", "-n", ns,
		"-l", fmt.Sprintf("app.kubernetes.io/name=%s", k8sName),
		"-o", "jsonpath={.items[0].metadata.name}",
	)
	podOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("get pods: %v\n%s", err, podOut)
	}
	podName := strings.TrimSpace(string(podOut))
	if podName == "" {
		t.Fatal("no pod found for release")
	}
	t.Logf("Pod: %s", podName)

	localPort = unusedTCPPort(t)

	ctx, cancel := context.WithCancel(context.Background())
	pfCmd := exec.CommandContext(ctx, kubectl, "port-forward", "-n", ns, podName,
		fmt.Sprintf("%d:%d", localPort, remotePort),
	)
	var pfStderr bytes.Buffer
	pfCmd.Stderr = &pfStderr

	if err := pfCmd.Start(); err != nil {
		cancel()
		t.Fatalf("kubectl port-forward: %v\n%s", err, pfStderr.String())
	}

	time.Sleep(2 * time.Second)

	t.Cleanup(func() {
		cancel()
		pfCmd.Wait()
	})
	return localPort, cancel
}

// startHostMockUpstream starts an HTTP server on the host's IP so that pods
// running in the k8s cluster can reach it.
func startHostMockUpstream(t *testing.T, handler http.HandlerFunc) (url string, close func()) {
	t.Helper()

	hostIP := "127.0.0.1"
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			hostIP = ipnet.IP.String()
			break
		}
	}

	listener, err := net.Listen("tcp", hostIP+":0")
	if err != nil {
		t.Fatalf("startHostMockUpstream listen on %s: %v", hostIP, err)
	}

	port := listener.Addr().(*net.TCPAddr).Port
	url = fmt.Sprintf("http://%s:%d", hostIP, port)

	srv := &http.Server{Handler: handler}
	go srv.Serve(listener)

	return url, func() {
		srv.Close()
		listener.Close()
	}
}

// ---------------------------------------------------------------------------
// Test: Deploy with mounted credentials and download a binary file.
// ---------------------------------------------------------------------------

func TestDeploy_FullE2E(t *testing.T) {
	kubectl, helm, docker := deployPrereqsOK(t)

	pdf := deploymentTestPDF()
	var authenticatedCalls atomic.Int32
	mockURL, mockClose := startHostMockUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer deploy-test-token" || r.Header.Get("Cookie") != "session=deploy-test-cookie" {
			http.Error(w, "upstream credentials missing", http.StatusUnauthorized)
			return
		}
		authenticatedCalls.Add(1)
		switch r.URL.Path {
		case "/api/download":
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("Content-Disposition", `attachment; filename="report.pdf"`)
			_, _ = w.Write(pdf)
		case "/api/echo", "/api/hello":
			okHandler()(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	defer mockClose()

	ct, remoteRepo := detectCluster(t)

	projectDir := genProject(t, "echoHeaders,sayHello,downloadReport", "")
	binName := filepath.Base(projectDir)
	imageTag := deployBuildImage(t, docker, projectDir)
	imageRepo, imageVer := deployMakeImageAvailable(t, docker, imageTag, ct, remoteRepo)

	ns := deployNamespace(t, kubectl)
	k8sFullname := "mcp-" + binName

	chartDir := filepath.Join(projectDir, "deploy", "helm")
	bootstrapKubernetesSecret(t, chartDir, ns,
		"MCP__UPSTREAM__DEFAULT__AUTH__STATIC__WEB_TOKEN=deploy-test-token\n"+
			"MCP__UPSTREAM__DEFAULT__AUTH__STATIC__COOKIE_TOKEN=session=deploy-test-cookie\n")
	chart := chartDir
	if packaged := os.Getenv("MCPFATHER_TEST_HELM_CHART"); packaged != "" {
		chart = packaged
	}
	releaseName := binName
	args := []string{
		"install", releaseName, chart,
		"-n", ns,
		"--set-string", fmt.Sprintf("secret.kubernetes.secretName=%s-mcp-secret", binName),
		"--set", fmt.Sprintf("fullnameOverride=%s", k8sFullname),
		"--set", fmt.Sprintf("nameOverride=%s", k8sFullname),
		"--set", fmt.Sprintf("image.repository=%s", imageRepo),
		"--set", fmt.Sprintf("image.tag=%s", imageVer),
		"--set", "image.pullPolicy=IfNotPresent",
		"--set", fmt.Sprintf("mcp_config.upstream.default.endpoint=%s", mockURL),
		"--set", "mcp_config.native_tools.expose.register_all_tools_by_default=true",
		"--timeout", "120s",
	}
	if out, err := exec.Command(helm, args...).CombinedOutput(); err != nil {
		t.Fatalf("helm install failed: %v\n%s", err, out)
	}
	t.Logf("Helm release %s installed in namespace %s", releaseName, ns)
	t.Cleanup(func() {
		exec.Command(helm, "uninstall", releaseName, "-n", ns, "--ignore-not-found", "--timeout=30s").Run()
	})
	if out, err := kubectlCmd("wait", "-n", ns, "--for=condition=Available",
		"deployment.apps/"+k8sFullname, "--timeout=180s").CombinedOutput(); err != nil {
		pods, _ := kubectlCmd("get", "pods", "-n", ns, "-o", "wide", "--request-timeout=15s").CombinedOutput()
		t.Fatalf("generated deployment did not become available: %v\n%s\n%s", err, out, pods)
	}

	port, cancel := deployPortForward(t, kubectl, ns, k8sFullname, 8080)
	defer cancel()
	baseURL := fmt.Sprintf("http://localhost:%d", port)
	waitForServer(t, baseURL)

	// Native tools
	for _, toolName := range []string{"EchoHeaders", "SayHello"} {
		result := callNativeTool(t, baseURL, toolName, nil)
		if !strings.Contains(result, `"status":"ok"`) {
			t.Errorf("%s: expected a successful upstream response, got %q", toolName, result)
		}
	}
	result := mustDownloadResult(t, callNativeTool(t, baseURL, "DownloadReport", nil))
	downloadURL, _ := result["url"].(string)
	name, _ := result["name"].(string)
	if filepath.Ext(name) != ".pdf" || result["size"] != float64(len(pdf)) ||
		!strings.HasPrefix(downloadURL, baseURL+"/_/tfs/download/DownloadReport/"+url.PathEscape(name)+"?token=") {
		t.Fatalf("unexpected authenticated download metadata: %#v", result)
	}
	download, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	downloaded, err := io.ReadAll(download.Body)
	download.Body.Close()
	if err != nil || download.StatusCode != http.StatusOK || download.Header.Get("Content-Type") != "application/pdf" || !bytes.Equal(downloaded, pdf) {
		t.Fatalf("downloaded PDF differs from upstream: HTTP %d, %d/%d bytes, read error %v", download.StatusCode, len(downloaded), len(pdf), err)
	}
	second, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	secondBody, readErr := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusOK || readErr != nil || !bytes.Equal(secondBody, pdf) {
		t.Fatalf("second PDF download: HTTP %d, %d/%d bytes, read error %v", second.StatusCode, len(secondBody), len(pdf), readErr)
	}
	t.Logf("Authenticated PDF verified byte-for-byte (%d bytes) on both downloads", len(pdf))
	if got := authenticatedCalls.Load(); got != 3 {
		t.Fatalf("expected three authenticated upstream calls, got %d", got)
	}

	// tools/list
	resp, _ := mcpHTTPCall(t, baseURL, "tools/list", map[string]interface{}{})
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "EchoHeaders") {
		t.Errorf("tools/list should contain EchoHeaders, got: %s", trimMsg(string(bodyBytes), 500))
	}
	t.Logf("tools/list response: %s", trimMsg(string(bodyBytes), 500))
}

func deploymentTestPDF() []byte {
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
	}
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return pdf.Bytes()
}

func TestDeploy_HelmDefaultValues_LintsAndInstalls(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not available")
	}
	projectDir := genProject(t, "echoHeaders", "")
	chartDir := filepath.Join(projectDir, "deploy", "helm")
	secretFile := filepath.Base(projectDir) + ".secret.env"

	// helm lint (client-side only, needs no image build or cluster)
	lintCmd := exec.Command(helm, "lint", chartDir)
	lintOut, err := lintCmd.CombinedOutput()
	if err != nil {
		t.Errorf("helm lint failed: %v\n%s", err, lintOut)
	}
	t.Logf("helm lint: %s", string(lintOut))

	tmplOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"mcp_config.upstream.default.endpoint=http://example.com",
		"mcp_config.server.tfs.base_uri=https://files.example.test/mcp",
		"mcp_config.server.tfs.clean_job_ttl_seconds=45s",
	)
	t.Logf("helm template: generated %d bytes", len(tmplOut))

	for _, kind := range []string{"Deployment", "Service", "ConfigMap"} {
		if !strings.Contains(tmplOut, fmt.Sprintf("\nkind: %s\n", kind)) {
			t.Errorf("expected kind %s in helm template output", kind)
		}
	}
	for _, want := range []string{
		"command:\n            - /usr/local/bin/server",
		"- --port\n            - \"8080\"",
		"base_uri: https://files.example.test/mcp",
		"clean_job_ttl_seconds: 45s",
		"port: 9991",
	} {
		if !strings.Contains(tmplOut, want) {
			t.Errorf("default helm template missing %q", want)
		}
	}

	backendOIDCOut := helmTemplate(t, helm, chartDir,
		"secret.kubernetes.secretName=external-mcp-secret",
		"mcp_config.upstream.default.auth.oidc.enabled=true",
		"mcp_config.upstream.default.auth.oidc.discovery_url=https://idp.example.com/.well-known/openid-configuration",
		"mcp_config.upstream.default.auth.oidc.client_id=mcp-client",
		"mcp_config.upstream.default.auth.static.web_token_file=/keys/static-token",
		"mcp_config.upstream.reports.auth.oidc.enabled=true",
		"mcp_config.upstream.reports.auth.oidc.auth_method=private_key_jwt",
		"mcp_config.upstream.reports.auth.oidc.client_private_key=${MCP__UPSTREAM__REPORTS__AUTH__OIDC__CLIENT_PRIVATE_KEY}",
		"mcp_config.upstream.reports.auth.oidc.client_private_key_file=/keys/reports.pem",
	)
	for _, want := range []string{
		`secretName: "external-mcp-secret"`,
		"key: env",
		"mountPath: /var/secret",
		`path: "` + secretFile + `"`,
		`- "/var/secret/` + secretFile + `"`,
		"client_id: mcp-client",
		"auth_method: client_secret_basic",
		"web_token_file: /keys/static-token",
		"auth_method: private_key_jwt",
		"client_private_key: ${MCP__UPSTREAM__REPORTS__AUTH__OIDC__CLIENT_PRIVATE_KEY}",
		"client_private_key_file: /keys/reports.pem",
	} {
		if !strings.Contains(backendOIDCOut, want) {
			t.Errorf("per-backend OIDC template missing %q", want)
		}
	}
	if strings.Contains(backendOIDCOut, "secretKeyRef:") || strings.Contains(backendOIDCOut, "kind: Secret\n") {
		t.Error("the chart should mount the credential bundle from an existing Secret")
	}

	for _, provider := range []struct {
		name           string
		settings, want []string
	}{
		{"gcp", []string{"secret.gcp.secretManagerName=projects/test/secrets/mcp/versions/3"},
			[]string{"kind: SecretProviderClass", "provider: gke", "driver: secrets-store-gke.csi.k8s.io", `path: "` + secretFile + `"`, "projects/test/secrets/mcp/versions/3"}},
		{"aws", []string{"secret.aws.region=us-east-1", "secret.aws.secretManagerName=mcp"},
			[]string{"kind: SecretProviderClass", "provider: aws", "driver: secrets-store.csi.k8s.io", `objectAlias: "` + secretFile + `"`, "us-east-1"}},
		{"azure", []string{"secret.azure.vaultName=fixture-vault", "secret.azure.tenantId=fixture-tenant", "secret.azure.clientId=fixture-client"},
			[]string{"kind: SecretProviderClass", "provider: azure", "clientID: \"fixture-client\"", `objectAlias: "` + secretFile + `"`}},
		{"alicloud", []string{"secret.alicloud.kmsInstanceId=kst-fixture"},
			[]string{"kind: SecretProviderClass", "provider: alibabacloud", `objectAlias: "` + secretFile + `"`, "kst-fixture.cryptoservice.kms.aliyuncs.com"}},
		{"vault", []string{"secret.vault.role=mcp-test", "secret.vault.secretName=secret/data/mcp"},
			[]string{"vault.hashicorp.com/agent-inject: \"true\"", "vault.hashicorp.com/secret-volume-path-env: /var/secret", "vault.hashicorp.com/agent-inject-file-env: " + secretFile, ".Data.data.env"}},
	} {
		out := helmTemplate(t, helm, chartDir, append([]string{"secret.provider=" + provider.name}, provider.settings...)...)
		for _, want := range provider.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s credential template missing %q", provider.name, want)
			}
		}
		if provider.name == "gcp" && strings.Contains(out, "\nkind: Secret\n") {
			t.Error("GCP CSI configuration must use SecretProviderClass without a static Secret")
		}
		if !strings.Contains(out, `- "/var/secret/`+secretFile+`"`) {
			t.Errorf("%s uses a different application credential path", provider.name)
		}
		if provider.name == "vault" && (strings.Contains(out, "mountPath: /var/secret") || strings.Contains(out, "name: credentials")) {
			t.Error("Vault Agent must own the credential mount")
		}
	}

	t.Run("envoy_route_contract", func(t *testing.T) {
		out := helmTemplate(t, helm, chartDir,
			"fullnameOverride=mcp-verifier",
			"ingress.envoy.enabled=true",
			"ingress.envoy.gatewayClassName=envoy-gateway",
			"service.port=8081",
		)
		for _, want := range []string{
			"\nkind: Gateway\n", "\nkind: HTTPRoute\n",
			"gatewayClassName: envoy-gateway",
			"parentRefs:\n    - name: mcp-verifier",
			"backendRefs:\n        - name: mcp-verifier\n          port: 8081",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("Envoy route template missing %q", want)
			}
		}
	})

	t.Run("unsupported_providers", func(t *testing.T) {
		for _, tc := range []struct{ settings, want string }{
			{"secret.provider=unknown", "secret.provider must be one of"},
			{"secret.provider=gcp,secret.gcp.providerName=unknown", "secret.gcp.providerName must be gke or gcp"},
		} {
			out, err := exec.Command(helm, "template", "test", chartDir, "--set", tc.settings).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("invalid provider settings rendered without expected error %q: %v\n%s", tc.want, err, out)
			}
		}
	})

	t.Run("bootstrap_values", func(t *testing.T) {
		payload := filepath.Join(t.TempDir(), "credentials.env")
		if err := os.WriteFile(payload, []byte("MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_SECRET=fixture-private-value\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, provider := range []struct {
			name string
			args []string
		}{
			{"gcp", []string{"--project", "test"}},
			{"aws", []string{"--region", "us-east-1"}},
			{"azure", []string{"--vault-name", "fixture-vault", "--resource-group", "fixture-rg", "--tenant-id", "fixture-tenant"}},
			{"alicloud", []string{"--kms-instance-id", "kst-primary", "--region", "cn-hangzhou", "--replica-instance-id", "kst-replica", "--replica-region", "cn-shanghai"}},
			{"vault", nil},
		} {
			args := []string{filepath.Join(chartDir, "bootstrap", "secret-setup.sh"), "--env-file", payload, provider.name, "--dry-run"}
			out, err := exec.Command("bash", append(args, provider.args...)...).Output()
			if err != nil || !strings.Contains(string(out), "provider: "+provider.name) || strings.Contains(string(out), "fixture-private-value") {
				t.Fatalf("bootstrap %s did not produce a credential-free values override: %v", provider.name, err)
			}
		}
	})

	mgmtDisabledOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"mcp_config.mgmt.enabled=false",
	)
	if strings.Contains(mgmtDisabledOut, "name: mgmt") || strings.Contains(mgmtDisabledOut, "path: /health") {
		t.Error("mgmt disabled template should not render mgmt port or health probes")
	}

	customPortOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"service.port=18889",
	)
	for _, want := range []string{
		"- --port\n            - \"18889\"",
		"containerPort: 18889",
		"port: 18889",
	} {
		if !strings.Contains(customPortOut, want) {
			t.Errorf("custom service.port template missing %q", want)
		}
	}

	persistenceOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"persistence.enabled=true",
	)
	expectedTFSMount := fmt.Sprintf("mountPath: /home/mcp/.%s/tfs", filepath.Base(projectDir))
	if !strings.Contains(persistenceOut, expectedTFSMount) {
		t.Errorf("persistence template missing TFS mount %q", expectedTFSMount)
	}

	nginxOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"ingress.nginx.enabled=true",
		"ingress.nginx.hosts[0].host=mcp.example.com",
		"ingress.nginx.hosts[0].paths[0].path=/mcp",
	)
	for _, want := range []string{"kind: Ingress", "host: \"mcp.example.com\"", "path: \"/mcp\""} {
		if !strings.Contains(nginxOut, want) {
			t.Errorf("nginx ingress template missing %q", want)
		}
	}

	envoyOut := helmTemplate(t, helm, chartDir,
		"image.repository=example.com/mcp",
		"image.tag=v1.0.0",
		"ingress.envoy.enabled=true",
		"ingress.envoy.hosts[0].host=mcp.example.com",
		"ingress.envoy.hosts[0].paths[0].path=/mcp",
	)
	for _, want := range []string{"kind: Gateway", "kind: HTTPRoute", "hostnames:\n    - \"mcp.example.com\"", "value: \"/mcp\""} {
		if !strings.Contains(envoyOut, want) {
			t.Errorf("envoy gateway template missing %q", want)
		}
	}
}

func TestConfig_HelmRuntimeDefaultsMatch(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not available")
	}
	project := genProject(t, "echoHeaders", "")
	bin := buildServer(t, project)
	configYAML, err := exec.Command(bin, "--print-default-config").Output()
	if err != nil {
		t.Fatal(err)
	}
	rendered := helmTemplate(t, helm, filepath.Join(project, "deploy", "helm"))
	decoder := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		var document struct {
			Kind string            `yaml:"kind"`
			Data map[string]string `yaml:"data"`
		}
		if err := decoder.Decode(&document); err != nil {
			t.Fatalf("read rendered ConfigMap: %v", err)
		}
		if document.Kind != "ConfigMap" {
			continue
		}
		var runtime, chart mcpconfig.Config
		if err := yaml.Unmarshal(configYAML, &runtime); err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal([]byte(document.Data["config.yaml"]), &chart); err != nil {
			t.Fatal(err)
		}
		want, got := reflect.ValueOf(runtime), reflect.ValueOf(chart)
		for i := range want.NumField() {
			if !reflect.DeepEqual(got.Field(i).Interface(), want.Field(i).Interface()) {
				t.Errorf("Helm and generated defaults differ for %s: got %#v, want %#v", want.Type().Field(i).Name, got.Field(i).Interface(), want.Field(i).Interface())
			}
		}
		return
	}
}

func helmTemplate(t *testing.T, helm, chartDir string, setValues ...string) string {
	t.Helper()
	args := []string{"template", filepath.Base(filepath.Dir(filepath.Dir(chartDir))), chartDir, "-n", "default"}
	for _, setValue := range setValues {
		args = append(args, "--set", setValue)
	}
	tmplCmd := exec.Command(helm, args...)
	tmplOut, err := tmplCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, tmplOut)
	}
	return string(tmplOut)
}

// deployRealInstall builds, deploys, and returns (namespace, releaseName).
// If wait is false the helm install does NOT block on pod readiness (useful for
// tests that only verify infra resources like PVC/Secret/Ingress were created).
func deployRealInstall(t *testing.T, kubectl, helm, docker, projectDir string, wait bool, helmSets ...string) (ns, releaseName string) {
	t.Helper()
	ns = deployNamespace(t, kubectl)
	imageTag := deployBuildImage(t, docker, projectDir)
	ct, remoteRepo := detectCluster(t)
	imageRepo, imageVer := deployMakeImageAvailable(t, docker, imageTag, ct, remoteRepo)

	binName := filepath.Base(projectDir)
	releaseName = binName
	// Prepend "mcp-" if release name starts with a digit (project dirs like "001"
	// fail Helm validation because k8s object names must start with a letter).
	k8sFullname := releaseName
	if len(releaseName) > 0 && releaseName[0] >= '0' && releaseName[0] <= '9' {
		k8sFullname = "mcp-" + releaseName
	}
	chartDir := filepath.Join(projectDir, "deploy", "helm")

	args := []string{
		"install", releaseName, chartDir,
		"-n", ns,
		"--set", fmt.Sprintf("fullnameOverride=%s", k8sFullname),
		"--set", fmt.Sprintf("nameOverride=%s", k8sFullname),
		"--set", fmt.Sprintf("image.repository=%s", imageRepo),
		"--set", fmt.Sprintf("image.tag=%s", imageVer),
		"--set", "image.pullPolicy=IfNotPresent",
		"--timeout", "60s",
	}
	if wait {
		args = append(args, "--wait")
	}
	if !strings.Contains(strings.Join(helmSets, " "), "secret.provider=") {
		bootstrapKubernetesSecret(t, chartDir, ns, "")
	}
	args = append(args, helmSets...)

	cmd := exec.Command(helm, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helm install failed: %v\n%s", err, out)
	}
	t.Logf("Helm release %s installed in namespace %s", releaseName, ns)

	t.Cleanup(func() {
		exec.Command(helm, "uninstall", releaseName, "-n", ns, "--ignore-not-found", "--timeout=30s").Run()
		kubectlCmd("delete", "namespace", ns, "--ignore-not-found", "--timeout=30s").Run()
	})
	return ns, releaseName
}

func TestDeploy_SecretGCP_HasSecretProviderClass(t *testing.T) {
	kubectl, helm, docker := deployPrereqsOK(t)

	// SecretProviderClass CRD is required; skip if not installed.
	if out, err := exec.Command(kubectl, "get", "crd", "secretproviderclasses.secrets-store.csi.x-k8s.io").CombinedOutput(); err != nil {
		t.Skipf("SecretProviderClass CRD not installed — skipping: %v\n%s", err, out)
	}

	projectDir := genProject(t, "echoHeaders", "")
	ns, releaseName := deployRealInstall(t, kubectl, helm, docker, projectDir, false,
		"--set", "secret.provider=gcp",
		"--set", "secret.gcp.secretManagerName=projects/my-gcp-project/secrets/mcp-secrets/versions/1",
		"--set", "mcp_config.upstream.default.endpoint=http://httpbin.org/anything",
	)

	spcOut, err := kubectlCmd("get", "secretproviderclass", "-n", ns,
		"-l", fmt.Sprintf("app.kubernetes.io/instance=%s", releaseName),
		"-o", "jsonpath={.items[0].metadata.name}",
	).CombinedOutput()
	if err != nil || len(strings.TrimSpace(string(spcOut))) == 0 {
		t.Fatalf("SecretProviderClass was not created: %v\n%s", err, spcOut)
	}
	// Also verify NO static Secret was created
	secOut, _ := kubectlCmd("get", "secret", "-n", ns,
		"-l", fmt.Sprintf("app.kubernetes.io/instance=%s", releaseName),
		"-o", "jsonpath={.items[*].metadata.name}",
	).CombinedOutput()
	if strings.TrimSpace(string(secOut)) != "" {
		t.Error("expected NO static Secret when provider=gcp")
	}
}

func TestDeploy_IngressEnvoy_HasGatewayAndRoute(t *testing.T) {
	kubectl, helm, docker := deployPrereqsOK(t)

	// Gateway API CRDs are required; skip if not installed.
	if out, err := exec.Command(kubectl, "get", "crd", "gateways.gateway.networking.k8s.io").CombinedOutput(); err != nil {
		t.Skipf("Gateway API CRDs not installed — skipping: %v\n%s", err, out)
	}
	for _, resource := range []string{"gateways.gateway.networking.k8s.io", "httproutes.gateway.networking.k8s.io"} {
		if out, err := exec.Command(kubectl, "get", resource, "-A", "--request-timeout=5s").CombinedOutput(); err != nil {
			t.Skipf("Gateway API %s is not healthy — skipping real install: %v\n%s", resource, err, out)
		}
	}

	projectDir := genProject(t, "echoHeaders", "")
	ns, releaseName := deployRealInstall(t, kubectl, helm, docker, projectDir, false,
		"--set", "ingress.envoy.enabled=true",
		"--set", "ingress.envoy.gatewayClassName=envoy-gateway",
		"--set", "mcp_config.upstream.default.endpoint=http://httpbin.org/anything",
	)

	for _, resource := range []string{"gateway", "httproute"} {
		out, err := kubectlCmd("get", resource, "-n", ns,
			"-l", fmt.Sprintf("app.kubernetes.io/instance=%s", releaseName),
			"-o", "jsonpath={.items[0].metadata.name}",
		).CombinedOutput()
		if err != nil || len(strings.TrimSpace(string(out))) == 0 {
			t.Fatalf("expected the deployed %s in %s: %v\n%s", resource, ns, err, out)
		}
	}
}
