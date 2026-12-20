package tests

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestOIDCForwardingMethodsAndIsolationE2E(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	keyFile := filepath.Join(home, "client.pem")
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := os.WriteFile(keyFile, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(home, "credentials.env")
	if err := os.WriteFile(bundle, fmt.Appendf(nil, "MCP__UPSTREAM__NAMED__AUTH__OIDC__CLIENT_PRIVATE_KEY=%q\n", keyPEM), 0600); err != nil {
		t.Fatal(err)
	}

	var basicRequests, jwtRequests atomic.Int32
	var rejectBasic atomic.Bool
	const basicID = "test:client"
	const basicSecret = "secret +%"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "http://" + r.Host
		if r.URL.Path == "/.well-known/openid-configuration" {
			json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "token_endpoint": issuer + "/token"})
			return
		}
		if r.URL.Path != "/token" || r.Method != http.MethodPost || r.FormValue("grant_type") != "client_credentials" {
			t.Errorf("unexpected token request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if id, secret, ok := r.BasicAuth(); ok {
			requestNumber := basicRequests.Add(1)
			if id != url.QueryEscape(basicID) || secret != url.QueryEscape(basicSecret) || r.FormValue("client_id") != "" || r.FormValue("client_secret") != "" || r.FormValue("client_assertion") != "" {
				t.Error("expected OAuth-encoded Basic credentials only")
			}
			if rejectBasic.Load() {
				http.Error(w, "invalid_client", http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"token_type":"bearer","access_token":"default-token-%d","expires_in":1}`, requestNumber)
			return
		}
		jwtRequests.Add(1)
		if r.FormValue("client_id") != "named-client" || r.FormValue("client_secret") != "" || r.FormValue("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			t.Error("expected private_key_jwt credentials only")
		}
		claims := &jwt.RegisteredClaims{}
		token, err := jwt.ParseWithClaims(r.FormValue("client_assertion"), claims, func(token *jwt.Token) (any, error) {
			if token.Header["kid"] != "named-key" || token.Header["typ"] != "client-authentication+jwt" {
				t.Error("unexpected JWT assertion headers")
			}
			return &key.PublicKey, nil
		}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer("named-client"), jwt.WithSubject("named-client"), jwt.WithAudience(issuer), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
		if err != nil || !token.Valid || claims.ID == "" || len(claims.Audience) != 1 || claims.IssuedAt == nil || claims.ExpiresAt.Sub(claims.IssuedAt.Time) != time.Minute {
			t.Errorf("invalid client assertion: %v", err)
			http.Error(w, "invalid assertion", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"token_type":"Bearer","access_token":"named-token","expires_in":60}`)
	}))
	t.Cleanup(provider.Close)

	api := startMockUpstream(okHandler())
	t.Cleanup(api.Close)
	inbound := startMockOIDCServer(t)
	agentToken := inbound.SignToken(t, map[string]interface{}{
		"iss": inbound.Issuer(), "sub": "agent", "aud": "oidc-forwarding-test", "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	project := genProject(t, "echoHeaders", "")
	config := fmt.Sprintf(`
server:
  auth:
    oidc:
      enabled: true
      discovery_url: %s/.well-known/openid-configuration
      audience: oidc-forwarding-test
upstream:
  default:
    endpoint: %s
    auth:
      oidc:
        enabled: true
        client_id: %q
  named:
    endpoint: %s
    auth:
      oidc:
        enabled: true
        discovery_url: %s/.well-known/openid-configuration
        client_id: named-client
        auth_method: private_key_jwt
        client_private_key: ${MCP__UPSTREAM__NAMED__AUTH__OIDC__CLIENT_PRIVATE_KEY}
        client_private_key_file: /missing/key.pem
        private_key_id: named-key
virtual_tools:
  - name: call_named
    description: Call the named upstream
    input_schema: {type: object}
    pipeline:
      - id: request
        kind: http
        spec: {upstream: named, method: GET, path: /named, parse: json}
      - id: response
        kind: return
        spec: {from: $request.body}
`, inbound.Issuer(), api.server.URL, basicID, api.server.URL, provider.URL)
	baseURL := startOIDCTestServer(t, project, home, config, bundle,
		"MCP__UPSTREAM__DEFAULT__AUTH__OIDC__DISCOVERY_URL="+provider.URL+"/.well-known/openid-configuration",
		"MCP__UPSTREAM__DEFAULT__AUTH__OIDC__AUTH_METHOD=client_secret_basic",
		"MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_SECRET="+basicSecret,
	)
	callNativeToolWithAuth(t, baseURL, agentToken, "EchoHeaders", nil)
	for range 2 {
		callNativeToolWithAuth(t, baseURL, agentToken, "call_named", nil)
	}
	api.mu.Lock()
	var headers []string
	for _, req := range api.requests {
		headers = append(headers, req.Authorization)
	}
	api.mu.Unlock()
	if !slices.Equal(headers, []string{"Bearer default-token-1", "Bearer named-token", "Bearer named-token"}) || jwtRequests.Load() != 1 {
		t.Fatalf("upstream credentials or cache mismatch: headers=%q JWT requests=%d", headers, jwtRequests.Load())
	}

	rejectBasic.Store(true)
	time.Sleep(time.Second)
	result := callNativeToolWithAuth(t, baseURL, agentToken, "EchoHeaders", nil)
	if !strings.Contains(result, "upstream") || !strings.Contains(result, "401") || basicRequests.Load() != 2 || api.requestCount() != 3 {
		t.Fatalf("expired credential should block forwarding: result=%q token requests=%d API requests=%d", result, basicRequests.Load(), api.requestCount())
	}
	rejectBasic.Store(false)
	callNativeToolWithAuth(t, baseURL, agentToken, "EchoHeaders", nil)
	api.mu.Lock()
	recovered := basicRequests.Load() == 3 && len(api.requests) == 4 && api.requests[3].Authorization == "Bearer default-token-3"
	api.mu.Unlock()
	if !recovered {
		t.Fatal("forwarding did not resume with a freshly issued token")
	}

	const keyEnv = "MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_PRIVATE_KEY"
	const keyPlaceholder = "${" + keyEnv + "}"
	for _, tc := range []struct{ name, inline, file, env, wantError string }{
		{"environment_before_file", keyPlaceholder, "/missing/key.pem", keyEnv + "=" + string(keyPEM), ""},
		{"inline_PEM", string(keyPEM), "/missing/key.pem", "", ""},
		{"file_with_unset_environment", keyPlaceholder, keyFile, "", ""},
		{"missing_key", keyPlaceholder, "", "", "missing OIDC private key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    auth:
      oidc:
        enabled: true
        discovery_url: %s/.well-known/openid-configuration
        client_id: named-client
        auth_method: private_key_jwt
        client_secret: unused-in-jwt-mode
        client_private_key: %q
        client_private_key_file: %q
        private_key_id: named-key
`, api.server.URL, provider.URL, tc.inline, tc.file)
			env := []string{"MCP__MGMT__ENABLED=false"}
			if tc.env != "" {
				env = append(env, tc.env)
			}
			base := startOIDCTestServer(t, project, t.TempDir(), config, "", env...)
			beforeRequests, beforeTokens := api.requestCount(), jwtRequests.Load()
			result := callNativeTool(t, base, "EchoHeaders", nil)
			if tc.wantError != "" {
				if !strings.Contains(result, tc.wantError) || api.requestCount() != beforeRequests || jwtRequests.Load() != beforeTokens {
					t.Fatalf("expected missing private key to block forwarding, got %q", result)
				}
				return
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if len(api.requests) != beforeRequests+1 || jwtRequests.Load() != beforeTokens+1 || api.requests[beforeRequests].Authorization != "Bearer named-token" {
				t.Fatal("expected the default upstream to use its private_key_jwt access token")
			}
		})
	}
}

func TestOIDCDefaultClientRejectsInvalidConfigE2E(t *testing.T) {
	project := genProject(t, "echoHeaders", "")
	bin := buildServer(t, project)
	const backendConfig = `
upstream:
  default:
    endpoint: %q
    auth:
      oidc:
        enabled: true
        discovery_url: https://iam.example.com/.well-known/openid-configuration
        client_id: test-client
        auth_method: %s
`
	for _, tc := range []struct{ name, config, env, want string }{
		{"unsupported_method", fmt.Sprintf(backendConfig, "https://api.example.com", "password"), "", "unsupported upstream.default.auth.oidc.auth_method"},
		{"missing_API_endpoint", fmt.Sprintf(backendConfig, "", "private_key_jwt"), "", "requires an explicit upstream.default.endpoint"},
		{"unscoped_config", "upstream:\n  oidc:\n    client_id: test-client\n", "", "configure credentials under upstream.<backend>.auth"},
		{"unscoped_environment", "", "MCP__UPSTREAM__OIDC__CLIENT_ID=test-client", "configure credentials with MCP__UPSTREAM__<BACKEND>__AUTH__ variables"},
		{"misplaced_backend_OIDC", "upstream:\n  reports:\n    oidc:\n      enabled: true\n", "", "configure credentials under upstream.<backend>.auth"},
		{"ambiguous_env_name", "upstream:\n  reports_api: {}\n  reports-api: {}\n", "", "share environment segment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeVirtualConfig(t, home, filepath.Base(project), tc.config)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "--transport", "http", "--port", fmt.Sprint(unusedTCPPort(t)))
			cmd.Env = testProcessEnv("HOME=" + home)
			if tc.env != "" {
				cmd.Env = append(cmd.Env, tc.env)
			}
			if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), tc.want) {
				t.Fatalf("expected server startup to reject the config: %v\n%s", err, output)
			}
		})
	}
}

func TestOIDCInvalidProviderResponsesE2E(t *testing.T) {
	project := genProject(t, "echoHeaders", "")
	for _, tc := range []struct {
		name, want string
	}{
		{"issuer mismatch", "discovery issuer does not match"},
		{"missing endpoint", "discovery token_endpoint"},
		{"insecure endpoint", "requires HTTPS"},
		{"invalid token type", "Bearer access token"},
		{"expired token", "invalid or elapsed lifetime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				issuer := "http://" + r.Host
				if r.URL.Path == "/token" {
					if tc.name == "expired token" {
						fmt.Fprint(w, `{"token_type":"Bearer","access_token":"expired","expires_in":0}`)
					} else {
						fmt.Fprint(w, `{"token_type":"DPoP","access_token":"invalid"}`)
					}
					return
				}
				doc := map[string]string{"issuer": issuer, "token_endpoint": issuer + "/token"}
				switch tc.name {
				case "issuer mismatch":
					doc["issuer"] += "/another-issuer"
				case "missing endpoint":
					delete(doc, "token_endpoint")
				case "insecure endpoint":
					doc["token_endpoint"] = "http://example.invalid/token"
				}
				json.NewEncoder(w).Encode(doc)
			}))
			t.Cleanup(provider.Close)
			api := startMockUpstream(okHandler())
			t.Cleanup(api.Close)
			config := fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    auth:
      oidc:
        enabled: true
        discovery_url: %s/.well-known/openid-configuration
        client_id: test-client
        client_secret: test-secret
      static:
        web_token: fallback-token
`, api.server.URL, provider.URL)
			baseURL := startOIDCTestServer(t, project, t.TempDir(), config, "")
			result := callNativeTool(t, baseURL, "EchoHeaders", nil)
			if !strings.Contains(result, tc.want) || api.requestCount() != 0 {
				t.Fatalf("forwarding should be blocked: result=%q API requests=%d", result, api.requestCount())
			}
		})
	}
}

func TestOIDCInboundDiscoveryRejectsIssuerMismatchE2E(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"issuer": "http://" + r.Host + "/another-issuer", "jwks_uri": "http://" + r.Host + "/keys",
		})
	}))
	t.Cleanup(provider.Close)
	project := genProject(t, "echoHeaders", "")
	home := t.TempDir()
	writeVirtualConfig(t, home, filepath.Base(project), fmt.Sprintf(`
server:
  auth:
    oidc:
      enabled: true
      discovery_url: %s/.well-known/openid-configuration
`, provider.URL))
	bin := buildServer(t, project)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--transport", "http", "--port", fmt.Sprint(unusedTCPPort(t)))
	cmd.Env = testProcessEnv("HOME=" + home)
	if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), "discovery issuer does not match") {
		t.Fatalf("expected server startup to reject discovery issuer: %v\n%s", err, output)
	}
}

func TestOIDCUploadForwardingE2E(t *testing.T) {
	var reject atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "http://" + r.Host
		if r.URL.Path == "/.well-known/openid-configuration" {
			json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "token_endpoint": issuer + "/token"})
			return
		}
		_, secret, basic := r.BasicAuth()
		if reject.Load() || !basic || secret != "test-secret" {
			http.Error(w, "invalid_client", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"token_type":"Bearer","access_token":"upload-token"}`)
	}))
	t.Cleanup(provider.Close)
	for _, tc := range []struct{ name, spec, operation, tool string }{
		{"binary", "case_c_octet_stream_spec.yaml", "installLicense", "InstallLicense"},
		{"multipart", "form_multipart_spec.yaml", "createMultipartResource", "CreateMultipartResource"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reject.Store(false)
			api := startMockUpstream(okHandler())
			t.Cleanup(api.Close)
			home := t.TempDir()
			file := filepath.Join(home, "upload.bin")
			if err := os.WriteFile(file, []byte("test upload"), 0600); err != nil {
				t.Fatal(err)
			}
			args := map[string]interface{}{"file": "@file://" + file}
			if tc.name == "multipart" {
				args["name"] = "test"
			}
			project := genProjectWithSpec(t, "testdata/"+tc.spec, tc.operation, "")
			baseURL := startOIDCTestServer(t, project, home, fmt.Sprintf(`
upstream:
  default:
    endpoint: %s
    auth:
      oidc:
        enabled: true
        discovery_url: %s/.well-known/openid-configuration
        client_id: test-client
        client_secret: test-secret
`, api.server.URL, provider.URL), "")
			callNativeTool(t, baseURL, tc.tool, args)
			api.mu.Lock()
			forwarded := len(api.requests) == 1 && api.requests[0].Authorization == "Bearer upload-token" && strings.Contains(string(api.requests[0].Body), "test upload")
			api.mu.Unlock()
			if !forwarded {
				t.Fatal("expected one authenticated file upload")
			}
			reject.Store(true)
			result := callNativeTool(t, baseURL, tc.tool, args)
			if !strings.Contains(result, "401") || api.requestCount() != 1 {
				t.Fatalf("upload should be blocked after token rejection: %q", result)
			}
		})
	}
}

func startOIDCTestServer(t *testing.T, project, home, config, envFile string, env ...string) string {
	t.Helper()
	writeVirtualConfig(t, home, filepath.Base(project), config)
	port := fmt.Sprint(unusedTCPPort(t))
	args := []string{"--transport", "http", "--port", port}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	cmd := exec.Command(buildServer(t, project), args...)
	cmd.Env = testProcessEnv(append(env, "HOME="+home)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
	})
	baseURL := "http://localhost:" + port
	waitForServer(t, baseURL)
	return baseURL
}
