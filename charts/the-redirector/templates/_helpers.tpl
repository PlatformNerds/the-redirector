{{/*
Expand the name of the chart.
*/}}
{{- define "the-redirector.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "the-redirector.fullname" -}}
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
{{- define "the-redirector.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "the-redirector.labels" -}}
helm.sh/chart: {{ include "the-redirector.chart" . }}
{{ include "the-redirector.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "the-redirector.selectorLabels" -}}
app.kubernetes.io/name: {{ include "the-redirector.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "the-redirector.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "the-redirector.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Return the config map name
*/}}
{{- define "the-redirector.configMapName" -}}
{{- if .Values.existingConfigMap }}
{{- .Values.existingConfigMap }}
{{- else }}
{{- include "the-redirector.fullname" . }}
{{- end }}
{{- end }}

{{/*
The configuration file: .Values.config with the addresses set by the chart
*/}}
{{- define "the-redirector.config" -}}
{{- $config := deepCopy .Values.config }}
{{- $server := $config.server }}
{{- $auth := $config.auth | default dict }}
{{- if or (hasKey $server "management_address") (hasKey $server "health_address") }}
{{- fail "config.server.management_address and health_address are set by the chart; use managementService.enabled and healthPort" }}
{{- end }}
{{- range $auth.api_keys }}
{{- if not (regexMatch "^\\$\\{\\w+\\}$" (toString .key)) }}
{{- fail (printf "config.auth.api_keys: the key of %q has to be a reference like ${NAME}, because the configuration is not secret" .name) }}
{{- end }}
{{- end }}
{{- with $auth.jwt }}
{{- if and .secret (not (regexMatch "^\\$\\{\\w+\\}$" (toString .secret))) }}
{{- fail "config.auth.jwt.secret has to be a reference like ${NAME}, because the configuration is not secret" }}
{{- end }}
{{- end }}
{{- if .Values.managementService.enabled }}
{{- if not (or $auth.enabled $server.insecure_management) }}
{{- fail "managementService.enabled needs config.auth.enabled" }}
{{- end }}
{{- $_ := set $server "management_address" "0.0.0.0" }}
{{- end }}
{{- $_ := set $server "health_address" (printf ":%v" .Values.healthPort) }}
{{- toYaml $config }}
{{- end }}
