{{- define "oa.name" -}}
{{- if contains "openapi-autoroute" .Release.Name }}{{ .Release.Name | trunc 53 | trimSuffix "-" }}{{ else }}{{ printf "%s-openapi-autoroute" .Release.Name | trunc 53 | trimSuffix "-" }}{{ end }}
{{- end }}
{{- define "oa.selector" -}}
app.kubernetes.io/name: openapi-autoroute
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}
{{- define "oa.labels" -}}
{{ include "oa.selector" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end }}
{{- define "oa.instance" -}}
{{ .Values.instance | default .Release.Name }}
{{- end }}
