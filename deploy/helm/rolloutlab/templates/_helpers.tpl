{{- define "rl.labels" -}}
app.kubernetes.io/part-of: rolloutlab
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}
{{- define "rl.apiURL" -}}{{ if .Values.api.tls.secretName }}https{{ else }}http{{ end }}://rolloutlab-api:8480{{- end -}}
{{- define "rl.labRunnerRole" -}}{{ .Release.Namespace }}-rolloutlab-lab-runner{{- end -}}
{{- define "rl.labNamespacesRole" -}}{{ .Release.Namespace }}-rolloutlab-lab-namespaces{{- end -}}
{{- define "rl.image" -}}{{ .Values.image.repository }}:{{ .Values.image.tag }}{{- end -}}
{{- /* Control-plane pods never run on dedicated lab nodes (RL-FR-35, specification sections 11 and
13): a required node affinity excludes every node carrying a lab node label. */ -}}
{{- define "rl.avoidLabNodes" -}}
{{- if and (eq .Values.worker.labMode "kube") .Values.worker.kube.labNodeSelector .Values.worker.kube.keepControlPlaneOffLabNodes }}
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
        - matchExpressions:
            {{- range $k, $v := .Values.worker.kube.labNodeSelector }}
            - {key: {{ $k | quote }}, operator: NotIn, values: [{{ $v | quote }}]}
            {{- end }}
{{- end }}
{{- end -}}
{{- define "rl.securityContext" -}}
runAsNonRoot: true
runAsUser: 10001
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
seccompProfile: {type: RuntimeDefault}
{{- end -}}
