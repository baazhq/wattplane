{{/* The name everything the release makes starts with. */}}
{{- define "wattplane.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 40 | trimSuffix "-" -}}
{{- end -}}

{{/* Labels of every object; .component is the program. */}}
{{- define "wattplane.labels" -}}
{{ include "wattplane.selectorLabels" . }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version | replace "+" "_" }}
wattplane.baaz.dev/component: {{ .component }}
{{- end -}}

{{- define "wattplane.selectorLabels" -}}
app.kubernetes.io/name: wattplane
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/*
Where the charts are, as helm names it. A registry with no host, such as
"baazhq", is an account on Docker Hub, which helm reaches at
registry-1.docker.io.
*/}}
{{- define "wattplane.chartRegistry" -}}
{{- $registry := trimSuffix "/" .Values.registry -}}
{{- $host := first (splitList "/" $registry) -}}
{{- if or (contains "." $host) (contains ":" $host) (eq $host "localhost") -}}
{{- printf "oci://%s" $registry -}}
{{- else -}}
{{- printf "oci://registry-1.docker.io/%s" $registry -}}
{{- end -}}
{{- end -}}

{{/* The image every program runs. */}}
{{- define "wattplane.image" -}}
{{- $repo := .Values.image.repository -}}
{{- if not $repo -}}
{{- $repo = ternary (printf "%s/wattplane" (trimSuffix "/" .Values.registry)) "wattplane" (ne .Values.registry "") -}}
{{- end -}}
{{- printf "%s:%s" $repo (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{/* What every pod takes from the values. */}}
{{- define "wattplane.podSpec" -}}
{{- with .Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/* host:port of the inventory manager inside the cluster. */}}
{{- define "wattplane.inventory" -}}
{{- printf "%s-inventory-manager.%s:%v" (include "wattplane.fullname" .) .Release.Namespace .Values.inventoryManager.service.port -}}
{{- end -}}

{{- define "wattplane.databaseSecret" -}}
{{- default (printf "%s-database" (include "wattplane.fullname" .)) .Values.database.existingSecret -}}
{{- end -}}

{{- define "wattplane.budgetSecret" -}}
{{- default (printf "%s-budget-token" (include "wattplane.fullname" .)) .Values.budget.existingSecret -}}
{{- end -}}

{{- define "wattplane.consoleSecret" -}}
{{- default (printf "%s-console" (include "wattplane.fullname" .)) .Values.console.existingSecret -}}
{{- end -}}

{{/*
A value the chart makes once and keeps: what the values say, else what the
Secret on the cluster already holds, else new random characters. Takes
.root, .secret (the Secret's name), .key, .value and .length.
*/}}
{{- define "wattplane.kept" -}}
{{- $have := (lookup "v1" "Secret" .root.Release.Namespace .secret) | default dict -}}
{{- $data := (get $have "data") | default dict -}}
{{- if .value -}}
{{- .value -}}
{{- else if hasKey $data .key -}}
{{- index $data .key | b64dec -}}
{{- else -}}
{{- randAlphaNum (int .length) -}}
{{- end -}}
{{- end -}}
