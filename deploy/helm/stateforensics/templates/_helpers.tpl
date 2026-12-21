{{- define "sf.name" -}}{{ .Release.Name }}-stateforensics{{- end -}}
{{- define "sf.labels" -}}
app.kubernetes.io/name: stateforensics
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end -}}
{{- /* persistence.enabled: true or false as set; unset (null) means "only when s3 is off", so
an existing S3 install is never moved to a new ReadWriteMany claim by an upgrade. */ -}}
{{- define "sf.persistenceOn" -}}
{{- $p := .Values.persistence | default dict -}}
{{- $s3 := and .Values.s3 .Values.s3.enabled -}}
{{- if kindIs "invalid" (get $p "enabled") }}{{ if not $s3 }}true{{ end }}{{ else if (get $p "enabled") }}true{{ end }}
{{- end -}}
{{- define "sf.sharedData" -}}
{{- $p := .Values.persistence | default dict -}}
{{- if (get $p "existingClaim") }}{{ get $p "existingClaim" }}{{ else if (include "sf.persistenceOn" .) }}{{ include "sf.name" . }}-data{{ end }}
{{- end -}}
{{- define "sf.validate" -}}
{{- if not (or .Values.s3.enabled (include "sf.sharedData" .)) }}
{{- fail "stateforensics: API and worker pods share content-addressed artifacts; set s3.enabled=true (with s3.endpoint), persistence.enabled=true or persistence.existingClaim (ReadWriteMany)" }}
{{- end }}
{{- if and .Values.s3.enabled (not .Values.s3.endpoint) }}
{{- fail "stateforensics: s3.enabled=true requires s3.endpoint" }}
{{- end }}
{{- if not (or .Values.api.tls.existingSecret .Values.api.tls.terminatedUpstream) }}
{{- fail "stateforensics: the API must not serve plaintext on the pod network; set api.tls.existingSecret (a kubernetes.io/tls Secret) or, when an Ingress or service mesh terminates TLS in front of it, api.tls.terminatedUpstream=true" }}
{{- end }}
{{- if and (ne .Values.service.type "ClusterIP") (not .Values.api.tls.existingSecret) }}
{{- fail "stateforensics: a NodePort or LoadBalancer service would expose the API without TLS; set api.tls.existingSecret or keep service.type=ClusterIP behind a TLS-terminating Ingress" }}
{{- end }}
{{- if and .Values.s3.enabled (regexMatch "^[A-Za-z][A-Za-z0-9+.-]*://[^/]+/.+|^[^:/]+(:[0-9]+)?/" (toString .Values.s3.endpoint)) }}
{{- fail "stateforensics: s3.endpoint must be host[:port] or https://host[:port] without a path (the bucket is s3.bucket)" }}
{{- end }}
{{- if and .Values.labWorker.enabled (not .Values.lab.enabled) }}
{{- fail "stateforensics: labWorker.enabled=true needs lab.enabled=true (lab workers run rehearsals against the lab profile)" }}
{{- end }}
{{- if not (or (include "sf.sharedData" .) .Values.bundleSigning.existingSecret) }}
{{- fail "stateforensics: pods would each generate their own bundle signing key; create a Secret from `stateforensics keygen` (SF_BUNDLE_SIGNING_KEY, SF_BUNDLE_PUBLIC_KEY) and set bundleSigning.existingSecret, or use a shared /data volume (persistence)" }}
{{- end }}
{{- end -}}
{{- /* sf.env takes the root context, or a dict with root and noLab (pods that must not
reach the lab: core workers and the connector when a separate lab worker pool exists). */ -}}
{{- define "sf.env" -}}
{{- $root := . }}{{ $noLab := false }}
{{- if hasKey . "root" }}{{ $root = .root }}{{ $noLab = .noLab }}{{ end }}
{{- with $root }}
- name: SF_DATA_DIR
  value: /data
- name: SF_IMPORT_ROOT
  value: /imports
{{- if and .Values.lab.enabled (not $noLab) }}
- name: SF_LAB_PROFILES
  value: "compose-demo@1=http://{{ include "sf.name" . }}-lab:8099"
- name: SF_LAB_ALLOW_HOSTS
  value: "{{ include "sf.name" . }}-lab"
{{- end }}
{{- with .Values.otel }}
- name: SF_OTEL_EXPORTER
  value: {{ .exporter | default "none" | quote }}
{{- if eq (.exporter | default "none") "otlp" }}
{{- if .otlpEndpoint }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .otlpEndpoint | quote }}
{{- end }}
- name: OTEL_TRACES_SAMPLER
  value: {{ .sampler | default "parentbased_always_on" | quote }}
{{- end }}
{{- end }}
{{- if and .Values.metrics .Values.metrics.enabled .Values.metrics.tokenSecret }}
- name: SF_METRICS_TOKEN
  valueFrom:
    secretKeyRef: { name: {{ .Values.metrics.tokenSecret | quote }}, key: SF_METRICS_TOKEN }
{{- end }}
{{- if .Values.s3.enabled }}
- name: SF_S3_ENDPOINT
  value: {{ .Values.s3.endpoint | quote }}
- name: SF_S3_BUCKET
  value: {{ .Values.s3.bucket | quote }}
{{- end }}
{{- with .Values.kafka.allowHosts }}
- name: SF_ALLOW_HOSTS
  value: {{ join "," . | quote }}
{{- end }}
{{- with .Values.quotas }}
{{- if .projectRunning }}
- name: SF_QUOTA_PROJECT_RUNNING
  value: {{ .projectRunning | quote }}
{{- end }}
{{- if .projectQueued }}
- name: SF_QUOTA_PROJECT_QUEUED
  value: {{ .projectQueued | quote }}
{{- end }}
{{- if .poolRunning }}
{{- $pr := list }}{{ range $k, $v := .poolRunning }}{{ $pr = append $pr (printf "%s=%v" $k $v) }}{{ end }}
- name: SF_QUOTA_POOL_RUNNING
  value: {{ join "," $pr | quote }}
{{- end }}
{{- end }}
{{- if .Values.clickhouse.url }}
- name: SF_CLICKHOUSE_URL
  value: {{ .Values.clickhouse.url | quote }}
- name: SF_CLICKHOUSE_DATABASE
  value: {{ .Values.clickhouse.database | quote }}
- name: SF_CLICKHOUSE_SYNC_SECONDS
  value: {{ .Values.clickhouse.syncSeconds | quote }}
{{- end }}
{{- end }}
{{- end -}}
{{- /* Prometheus scrape annotations for a pod template (port: where /metrics is served). */ -}}
{{- define "sf.scrapeAnnotations" -}}
{{- if and .root.Values.metrics .root.Values.metrics.enabled -}}
annotations:
  prometheus.io/scrape: "true"
  prometheus.io/port: {{ .port | quote }}
  prometheus.io/path: /metrics
{{- end }}
{{- end -}}
{{- define "sf.pod" -}}
securityContext: {{- toYaml .root.Values.podSecurityContext | nindent 2 }}
automountServiceAccountToken: false
containers:
  - name: {{ .name }}
    image: "{{ .root.Values.image.repository }}:{{ .root.Values.image.tag }}"
    imagePullPolicy: {{ .root.Values.image.pullPolicy }}
    command: ["/usr/local/bin/stateforensics-{{ .command | default .name }}"]
    securityContext: {{- toYaml .root.Values.securityContext | nindent 6 }}
    envFrom:
      - secretRef:
          name: {{ .root.Values.existingSecret }}
      {{- with .root.Values.bundleSigning.existingSecret }}
      - secretRef:
          name: {{ . }}
      {{- end }}
      {{- with .root.Values.clickhouse.existingSecret }}
      - secretRef:
          name: {{ . }}
      {{- end }}
    env: {{- include "sf.env" (dict "root" .root "noLab" (default false .noLab)) | nindent 6 }}
      {{- with .extraEnv }}{{ toYaml . | nindent 6 }}{{ end }}
    {{- with .ports }}
    ports: {{- toYaml . | nindent 6 }}
    {{- end }}
    {{- with .probes }}{{ toYaml . | nindent 4 }}{{ end }}
    resources: {{- toYaml (.resources | default dict) | nindent 6 }}
    volumeMounts:
      - { name: data, mountPath: /data }
      - { name: imports, mountPath: /imports, readOnly: true }
      - { name: tmp, mountPath: /tmp }
      {{- if .tls }}
      - { name: tls, mountPath: /tls, readOnly: true }
      {{- end }}
volumes:
  - name: data
    {{- with (include "sf.sharedData" .root) }}
    persistentVolumeClaim: { claimName: {{ . }} }
    {{- else }}
    emptyDir: {}
    {{- end }}
  - name: imports
    {{- if .root.Values.imports.existingClaim }}
    persistentVolumeClaim: { claimName: {{ .root.Values.imports.existingClaim }}, readOnly: true }
    {{- else }}
    emptyDir: {}
    {{- end }}
  - name: tmp
    emptyDir: {}
  {{- with .tls }}
  - name: tls
    secret: { secretName: {{ . }} }
  {{- end }}
{{- end -}}
