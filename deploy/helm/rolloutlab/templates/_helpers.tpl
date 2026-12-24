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
{{- /* Secrets from a secret manager (Master §17.3; docs/guides/secrets.md): every secret reaches the
pods as a mounted file named by a *_FILE variable, never as an environment value or an argument. */ -}}
{{- define "rl.secretEnv" -}}
{{- if .Values.secrets.signingKey.secretName }}
- {name: ROLLOUTLAB_SIGNING_KEY_FILE, value: /secrets/signing/signing.key}
{{- end }}
{{- if .Values.secrets.signingKey.retiredKeysConfigMap }}
- {name: ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE, value: /secrets/signing-retired/signing.retired}
{{- end }}
{{- end -}}
{{- define "rl.webhookEnv" -}}
{{- range .Values.secrets.webhooks }}
{{- if not (regexMatch "^ROLLOUTLAB_WEBHOOK_SECRET_[A-Z0-9_]{1,64}$" (toString .env)) }}{{- fail "secrets.webhooks[].env must match ROLLOUTLAB_WEBHOOK_SECRET_[A-Z0-9_]{1,64}" }}{{- end }}
- {name: {{ printf "%s_FILE" .env }}, value: {{ printf "/secrets/webhooks/%s/current" .env | quote }}}
{{- if .previousKey }}
- {name: {{ printf "%s_PREVIOUS_FILE" .env }}, value: {{ printf "/secrets/webhooks/%s/previous" .env | quote }}}
- {name: {{ printf "%s_PREVIOUS_UNTIL" .env }}, value: {{ required "secrets.webhooks[].previousUntil (RFC 3339) is required with previousKey: the rotation grace window must end" .previousUntil | quote }}}
{{- end }}
{{- end }}
{{- end -}}
{{- define "rl.secretMounts" -}}
{{- if .Values.secrets.signingKey.secretName }}
- {name: signing-key, mountPath: /secrets/signing, readOnly: true}
{{- end }}
{{- if .Values.secrets.signingKey.retiredKeysConfigMap }}
- {name: signing-retired, mountPath: /secrets/signing-retired, readOnly: true}
{{- end }}
{{- if .Values.secrets.csi.secretProviderClass }}
- {name: secrets-store, mountPath: /mnt/secrets-store, readOnly: true}
{{- end }}
{{- end -}}
{{- define "rl.webhookMounts" -}}
{{- range $i, $w := .Values.secrets.webhooks }}
- {name: {{ printf "webhook-%d" $i }}, mountPath: {{ printf "/secrets/webhooks/%s" $w.env | quote }}, readOnly: true}
{{- end }}
{{- end -}}
{{- define "rl.secretVolumes" -}}
{{- with .Values.secrets.signingKey.secretName }}
# 0440 with the pod fsGroup: the server user reads the key, other users cannot (bundle.LoadMountedSigner).
- {name: signing-key, secret: {secretName: {{ . }}, defaultMode: 0440, items: [{key: signing.key, path: signing.key}]}}
{{- end }}
{{- with .Values.secrets.signingKey.retiredKeysConfigMap }}
- {name: signing-retired, configMap: {name: {{ . }}, items: [{key: signing.retired, path: signing.retired}]}}
{{- end }}
{{- with .Values.secrets.csi.secretProviderClass }}
- name: secrets-store
  csi: {driver: secrets-store.csi.k8s.io, readOnly: true, volumeAttributes: {secretProviderClass: {{ . }}}}
{{- end }}
{{- end -}}
{{- define "rl.webhookVolumes" -}}
{{- range $i, $w := .Values.secrets.webhooks }}
- name: {{ printf "webhook-%d" $i }}
  secret:
    secretName: {{ required "secrets.webhooks[].secretName is required" $w.secretName }}
    items:
      - {key: {{ default "current" $w.key }}, path: current}
      {{- if $w.previousKey }}
      - {key: {{ $w.previousKey }}, path: previous}
      {{- end }}
{{- end }}
{{- end -}}
{{- define "rl.podSecurityContext" -}}
{{- if .Values.secrets.signingKey.secretName }}
securityContext: {fsGroup: 10001, fsGroupChangePolicy: OnRootMismatch}
{{- end }}
{{- end -}}
