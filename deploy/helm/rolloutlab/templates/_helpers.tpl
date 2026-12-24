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
{{- /* Spread replicas of one component over nodes (specification 17.4 pod disruptions): soft by
default (ScheduleAnyway), so a single-node cluster still schedules every replica. */ -}}
{{- define "rl.topologySpread" -}}
{{- $ts := .root.Values.topologySpread }}
{{- if $ts.enabled }}
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: {{ $ts.topologyKey | quote }}
    whenUnsatisfiable: {{ $ts.whenUnsatisfiable }}
    labelSelector: {matchLabels: {app.kubernetes.io/name: {{ .name }}}}
{{- end }}
{{- end -}}
{{- /* preStop pause before SIGTERM, so endpoints and load balancers stop sending new requests to a
terminating pod before it drains (Kubernetes >= 1.30 sleep action; 0 turns it off). */ -}}
{{- define "rl.preStop" -}}
{{- if gt (int .Values.gracefulShutdown.preStopSleepSeconds) 0 }}
lifecycle:
  preStop: {sleep: {seconds: {{ int .Values.gracefulShutdown.preStopSleepSeconds }}}}
{{- end }}
{{- end -}}
{{- /* Load-shedding limits (RL-NFR-08): empty uses the built-in default; anything else must be a
whole number in range. */ -}}
{{- define "rl.limitValue" -}}
{{- $v := toString .value }}
{{- if not (regexMatch "^[0-9]+$" $v) }}{{ fail (printf "%s must be a whole number from 1 to %d, got %q" .name (int .max) $v) }}{{ end }}
{{- if or (lt (atoi $v) 1) (gt (atoi $v) (int .max)) }}{{ fail (printf "%s must be a whole number from 1 to %d, got %q" .name (int .max) $v) }}{{ end }}
{{- $v | quote }}
{{- end -}}
{{- define "rl.securityContext" -}}
runAsNonRoot: true
runAsUser: 10001
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
seccompProfile: {type: RuntimeDefault}
{{- end -}}
