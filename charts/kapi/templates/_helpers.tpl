{{- define "kapi.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "kapi.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "kapi.labels" -}}
app.kubernetes.io/name: {{ include "kapi.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "kapi.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kapi.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "kapi.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "kapi.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "kapi.image" -}}
{{- $tag := toString (default .Chart.AppVersion .Values.image.tag) -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end -}}
{{- end -}}

{{- define "kapi.proxyPort" -}}
{{- regexFind "[0-9]+$" (.Values.config.proxy_listen | default ":8080") | default "8080" -}}
{{- end -}}

{{- define "kapi.trustedProxyPort" -}}
{{- regexFind "[0-9]+$" (.Values.config.trusted_proxy_listen | default ":8081") | default "8081" -}}
{{- end -}}

{{- define "kapi.adminPort" -}}
{{- regexFind "[0-9]+$" (.Values.config.admin_listen | default ":9090") | default "9090" -}}
{{- end -}}

{{/* The config, with the host names of the admin Ingress and HTTPRoute in admin_hosts, which takes no wildcards. */}}
{{- define "kapi.config" -}}
{{- $hosts := .Values.config.admin_hosts | default list -}}
{{- if .Values.ingress.admin.enabled -}}
{{- $hosts = concat $hosts .Values.ingress.admin.hosts -}}
{{- end -}}
{{- if .Values.httpRoute.admin.enabled -}}
{{- $hosts = concat $hosts .Values.httpRoute.admin.hostnames -}}
{{- end -}}
{{- $config := deepCopy .Values.config -}}
{{- range $hosts | uniq -}}
{{- if not (contains "*" .) -}}
{{- $_ := set $config "admin_hosts" (append ($config.admin_hosts | default list) . | uniq) -}}
{{- end -}}
{{- end -}}
{{- toYaml $config -}}
{{- end -}}
