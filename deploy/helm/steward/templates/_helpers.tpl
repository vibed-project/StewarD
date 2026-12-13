{{- define "steward.name" -}}steward{{- end -}}

{{- define "steward.fullname" -}}
{{- if contains "steward" .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-steward" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "steward.selectorLabels" -}}
app.kubernetes.io/name: {{ include "steward.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "steward.labels" -}}
{{ include "steward.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "steward.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- .Values.serviceAccount.name | default (include "steward.fullname" .) -}}
{{- else -}}
{{- .Values.serviceAccount.name | default "default" -}}
{{- end -}}
{{- end -}}

{{/* The public URL, checked: https://host[:port], no path. */}}
{{- define "steward.publicURL" -}}
{{- $u := required "publicURL is required" .Values.publicURL -}}
{{- $p := urlParse $u -}}
{{- if or (ne $p.scheme "https") (not $p.host) (and $p.path (ne $p.path "/")) -}}
{{- fail (printf "publicURL %q: must be https://host[:port] with no path" $u) -}}
{{- end -}}
{{- trimSuffix "/" $u -}}
{{- end -}}

{{- define "steward.publicHost" -}}
{{- (urlParse (include "steward.publicURL" .)).hostname -}}
{{- end -}}

{{/* Ports scheme: https when the pod serves TLS. */}}
{{- define "steward.scheme" -}}
{{- if .Values.tls.existingSecret -}}HTTPS{{- else -}}HTTP{{- end -}}
{{- end -}}
