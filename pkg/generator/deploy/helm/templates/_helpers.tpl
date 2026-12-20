{{/*
Expand the name of the chart.
*/}}
{{- define "__MCP_SERVER_NAME__.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "__MCP_SERVER_NAME__.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "__MCP_SERVER_NAME__.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "__MCP_SERVER_NAME__.labels" -}}
helm.sh/chart: {{ include "__MCP_SERVER_NAME__.chart" . | quote }}
{{ include "__MCP_SERVER_NAME__.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
app.kubernetes.io/part-of: mcpfather
{{- end }}

{{/*
Selector labels
*/}}
{{- define "__MCP_SERVER_NAME__.selectorLabels" -}}
app.kubernetes.io/name: {{ include "__MCP_SERVER_NAME__.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "__MCP_SERVER_NAME__.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "__MCP_SERVER_NAME__.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "__MCP_SERVER_NAME__.secretProvider" -}}
{{- $provider := .Values.secret.provider -}}
{{- if not (has $provider (list "kubernetes" "gcp" "aws" "azure" "alicloud" "vault")) -}}
{{- fail "secret.provider must be one of kubernetes | gcp | aws | azure | alicloud | vault" -}}
{{- end -}}
{{- $provider -}}
{{- end }}

{{- define "__MCP_SERVER_NAME__.usesSecretCSI" -}}
{{- if has (include "__MCP_SERVER_NAME__.secretProvider" .) (list "gcp" "aws" "azure" "alicloud") -}}true{{- end -}}
{{- end -}}

{{- define "__MCP_SERVER_NAME__.secretDir" -}}
/var/secret
{{- end -}}

{{- define "__MCP_SERVER_NAME__.secretFileName" -}}
__MCP_SERVER_NAME__.secret.env
{{- end -}}

{{- define "__MCP_SERVER_NAME__.vaultAnnotations" -}}
{{- $path := required "secret.vault.secretName is required" .Values.secret.vault.secretName -}}
{{- $version := toString .Values.secret.vault.kvVersion -}}
{{- if not (has $version (list "1" "2")) -}}
{{- fail "secret.vault.kvVersion must be 1 or 2" -}}
{{- end -}}
vault.hashicorp.com/agent-inject: "true"
vault.hashicorp.com/agent-pre-populate-only: "true"
vault.hashicorp.com/role: {{ required "secret.vault.role is required" .Values.secret.vault.role | quote }}
vault.hashicorp.com/secret-volume-path-env: {{ include "__MCP_SERVER_NAME__.secretDir" . }}
vault.hashicorp.com/agent-inject-file-env: {{ include "__MCP_SERVER_NAME__.secretFileName" . | quote }}
vault.hashicorp.com/agent-inject-secret-env: {{ $path | quote }}
vault.hashicorp.com/agent-inject-template-env: {{ printf "{{- with secret %q -}}{{ %s }}{{- end -}}" $path (ternary ".Data.env" ".Data.data.env" (eq $version "1")) | quote }}
{{- end }}

{{/*
Return "true" when Envoy Gateway API should be used, else "".
*/}}
{{- define "__MCP_SERVER_NAME__.useEnvoyGateway" -}}
{{- if .Values.ingress.envoy.enabled }}true{{- end }}
{{- end }}

{{/*
Return "true" when standard Ingress (nginx) should be used, else "".
*/}}
{{- define "__MCP_SERVER_NAME__.useNginxIngress" -}}
{{- if .Values.ingress.nginx.enabled }}true{{- end }}
{{- end }}
