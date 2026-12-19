package generator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretSetupProviderCommands(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required for the cloud CLI contract tests")
	}
	dir := t.TempDir()
	secret := filepath.Join(dir, "fixture.env")
	if err := os.WriteFile(secret, []byte("MCP__UPSTREAM__DEFAULT__AUTH__OIDC__CLIENT_SECRET=fixture-payload\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const stub = `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$BOOTSTRAP_CALLS"
case "${0##*/}:$*" in
  gcloud:*'secrets describe'*) echo NOT_FOUND >&2; exit 1 ;;
  gcloud:*'secrets create'*) jq -e '.userManaged.replicas[0].customerManagedEncryption.kmsKeyName | contains("us-west1")' >/dev/null ;;
  gcloud:*'versions add'*) echo projects/test/secrets/fixture/versions/3 ;;
  aws:*'describe-secret'*ReplicationStatus*) echo None ;;
  aws:*'describe-secret'*) echo ResourceNotFoundException >&2; exit 1 ;;
  aws:*'create-secret'*) echo arn:aws:secretsmanager:us-east-1:123456789012:secret:fixture ;;
  az:*'keyvault show'*) echo fixture-tenant ;;
  aliyun:*'DescribeSecret --region cn-hangzhou'*) echo Forbidden.ResourceNotFound >&2; exit 1 ;;
  aliyun:*DescribeSecret*) echo '{"DKMSInstanceId":"kst-replica"}' ;;
  aliyun:*CreateSecret*)
    while [[ $1 != --cli-input-json ]]; do shift; done
    jq -e '.DKMSInstanceId == "kst-primary" and (.SecretData | contains("fixture-payload"))' "$2" >/dev/null
    jq -r .VersionId "$2" > "$BOOTSTRAP_CALLS.version" ;;
  aliyun:*ListSecretVersionIds*)
    jq -n --arg version "$(<"$BOOTSTRAP_CALLS.version")" '{VersionIds:{VersionId:[{VersionId:$version}]}}' ;;
esac
`
	script := filepath.Join("deploy", "helm", "bootstrap", "secret-setup.sh")
	for _, tc := range []struct {
		provider string
		tool     string
		args     []string
		calls    []string
		value    string
	}{
		{"gcp", "gcloud", []string{"--project", "test", "--location", "us-west1", "--kms-key", "projects/test/locations/us-west1/keyRings/sm/cryptoKeys/key"}, []string{"--replication-policy-file=-", "--data-file=" + secret}, "projects/test/secrets/fixture/versions/3"},
		{"aws", "aws", []string{"--region", "us-east-1", "--kms-key-id", "key", "--replica-region", "us-west-2", "--replica-kms-key-id", "replica-key", "--cross-account-replica-arn", "arn:aws:secretsmanager:us-east-1:444455556666:secret:fixture", "--replication-role-arn", "arn:aws:iam::123456789012:role/test", "--replica-restriction", "SameOrg"}, []string{"Region=us-west-2,KmsKeyId=replica-key", "associate-cross-account-replica", "--replica-restriction SameOrg", "--replication-role-arn arn:aws:iam::123456789012:role/test"}, "secretManagerName:"},
		{"azure", "az", []string{"--vault-name", "fixture-vault", "--resource-group", "fixture-rg", "--tenant-id", "fixture-tenant"}, []string{"--resource-group fixture-rg", "--file " + secret + " --encoding utf-8 --output none"}, "tenantId: \"fixture-tenant\""},
		{"alicloud", "aliyun", []string{"--kms-instance-id", "kst-primary", "--region", "cn-hangzhou", "--replica-instance-id", "kst-replica", "--replica-region", "cn-shanghai"}, []string{"CreateSecret --region cn-hangzhou --cli-input-json", "ListSecretVersionIds --region cn-shanghai"}, "kmsInstanceId: \"kst-primary\""},
		{"vault", "vault", []string{"--mount", "kv-prod", "--kv-version", "1", "--vault-path", "app/config"}, []string{"kv put -mount=kv-prod app/config env=@" + secret}, "secretName: \"kv-prod/app/config\""},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, tc.tool), []byte(stub), 0700); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, tc.provider+".calls")
			args := append([]string{script, "--env-file", secret, "--secret-name", "fixture", tc.provider}, tc.args...)
			cmd := exec.Command("bash", args...)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "BOOTSTRAP_CALLS="+calls)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), tc.value) || strings.Contains(string(out), "fixture-payload") {
				t.Fatalf("unexpected bootstrap result: %v\n%s", err, out)
			}
			log, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.calls {
				if !strings.Contains(string(log), want) {
					t.Errorf("missing provider CLI arguments %q", want)
				}
			}
			if strings.Contains(string(log), "fixture-payload") {
				t.Error("credential payload appeared in command arguments")
			}
		})
	}
}
