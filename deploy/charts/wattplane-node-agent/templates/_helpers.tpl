{{/* The name of everything the release makes. */}}
{{- define "node-agent.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "node-agent.selectorLabels" -}}
app.kubernetes.io/name: node-agent
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "node-agent.labels" -}}
{{ include "node-agent.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
wattplane.baaz.dev/component: node-agent
{{- end -}}

{{/* The Secret that holds the site's token. */}}
{{- define "node-agent.tokenSecret" -}}
{{- default (printf "%s-token" (include "node-agent.fullname" .)) .Values.site.existingSecret -}}
{{- end -}}

{{/* The namespace of the DCGM exporter pods. */}}
{{- define "node-agent.dcgmNamespace" -}}
{{- dig "dcgm" "namespace" "gpu-operator" .Values.config -}}
{{- end -}}

{{/* The image the agents run. */}}
{{- define "node-agent.image" -}}
{{- $repo := .Values.image.repository -}}
{{- if not $repo -}}
{{- $repo = ternary (printf "%s/wattplane" (trimSuffix "/" .Values.registry)) "wattplane" (ne .Values.registry "") -}}
{{- end -}}
{{- printf "%s:%s" $repo (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}
