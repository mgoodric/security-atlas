{{/*
_helpers.tpl — shared template helpers for the security-atlas chart.
Standard helm-create style name/fullname/label helpers plus a few
chart-specific ones for the per-component (atlas / web / nats / minio)
naming and the DSN / secret-name resolution.
*/}}

{{/* Base name, truncated to the 63-char K8s name limit. */}}
{{- define "security-atlas.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Fully qualified app name. If fullnameOverride is set it wins; otherwise
release-name + chart-name, de-duplicated when the release name already
contains the chart name (the helm-create convention).
*/}}
{{- define "security-atlas.fullname" -}}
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

{{/* Chart name + version, for the helm.sh/chart label. */}}
{{- define "security-atlas.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Common labels applied to every object. */}}
{{- define "security-atlas.labels" -}}
helm.sh/chart: {{ include "security-atlas.chart" . }}
{{ include "security-atlas.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/* Selector labels — the stable subset, never mutated after first apply. */}}
{{- define "security-atlas.selectorLabels" -}}
app.kubernetes.io/name: {{ include "security-atlas.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Per-component selector labels. Pass a dict with `context` (root) and
`component` (e.g. "atlas", "web", "nats", "minio"). Used so each
Deployment / StatefulSet selects only its own pods.
*/}}
{{- define "security-atlas.componentSelectorLabels" -}}
{{- $ctx := .context -}}
app.kubernetes.io/name: {{ include "security-atlas.name" $ctx }}
app.kubernetes.io/instance: {{ $ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* Per-component full labels (common labels + component label). */}}
{{- define "security-atlas.componentLabels" -}}
{{- $ctx := .context -}}
helm.sh/chart: {{ include "security-atlas.chart" $ctx }}
app.kubernetes.io/name: {{ include "security-atlas.name" $ctx }}
app.kubernetes.io/instance: {{ $ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- if $ctx.Chart.AppVersion }}
app.kubernetes.io/version: {{ $ctx.Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ $ctx.Release.Service }}
{{- end -}}

{{/*
Name of the Secret the atlas / web / migration pods read credentials from.
When `secrets.existingSecret` is set the operator pre-created it (the
production path — no inline secrets in values); otherwise the chart renders
one named "<fullname>-secrets" from inline values (the dev convenience path).
*/}}
{{- define "security-atlas.secretName" -}}
{{- if .Values.secrets.existingSecret -}}
{{- .Values.secrets.existingSecret -}}
{{- else -}}
{{- printf "%s-secrets" (include "security-atlas.fullname" .) -}}
{{- end -}}
{{- end -}}

{{/* Name of the non-secret env ConfigMap. */}}
{{- define "security-atlas.configMapName" -}}
{{- printf "%s-config" (include "security-atlas.fullname" .) -}}
{{- end -}}

{{/* In-cluster NATS URL the atlas server connects to. */}}
{{- define "security-atlas.natsUrl" -}}
{{- printf "nats://%s-nats:4222" (include "security-atlas.fullname" .) -}}
{{- end -}}

{{/*
S3 endpoint the atlas server uses for the artifact store. When the bundled
MinIO is enabled, point at the in-cluster MinIO Service; otherwise use the
operator-supplied external endpoint from values.
*/}}
{{- define "security-atlas.s3Endpoint" -}}
{{- if .Values.minio.enabled -}}
{{- printf "http://%s-minio:9000" (include "security-atlas.fullname" .) -}}
{{- else -}}
{{- required "artifacts.s3Endpoint is required when minio.enabled is false" .Values.artifacts.s3Endpoint -}}
{{- end -}}
{{- end -}}

{{/* ServiceAccount name used by the workload pods. */}}
{{- define "security-atlas.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "security-atlas.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{/*
#3289: what the chart can tell about the atlas image and the in-process backup.
Returns YAML: tag, version ("" when the tag is not a version), inRange (the
image has the backup but not ATLAS_BACKUP_ENABLED), askedOn (extraEnv sets it
true), ownDSN (extraEnv sets DATABASE_URL) and disabled (the backup will not run).
*/}}
{{- define "security-atlas.backupFacts" -}}
{{- $tag := .Values.atlas.image.tag | default .Values.image.tag | default .Chart.AppVersion | toString -}}
{{- $version := $tag | splitList "@" | first | trimPrefix "v" -}}
{{- /*
"X.Y" is read as "X.Y.0". "1" and "2" are the floating major tags of releases
that are in range. "1" never moves again. "2" moves if the release after 2.1.0
is another 2.x, which the chart learns from its own appVersion (#3295).
*/ -}}
{{- if regexMatch "^[0-9]+\\.[0-9]+$" $version -}}{{- $version = printf "%s.0" $version -}}{{- end -}}
{{- if eq $version "1" -}}{{- $version = "1.21.0" -}}{{- end -}}
{{- if eq $version "2" -}}
{{- $version = "2.1.0" -}}
{{- if semverCompare ">2.1.0, <3.0.0" .Chart.AppVersion -}}{{- $version = .Chart.AppVersion -}}{{- end -}}
{{- end -}}
{{- if not (regexMatch "^[0-9]+\\.[0-9]+\\.[0-9]+$" $version) -}}{{- $version = "" -}}{{- end -}}
{{- $inRange := false -}}
{{- if $version -}}{{- $inRange = semverCompare ">=1.18.0, <=2.1.0" $version -}}{{- end -}}
{{- $askedOn := false -}}
{{- $askedOff := true -}}
{{- $ownDSN := false -}}
{{- range .Values.atlas.extraEnv -}}
{{- if eq .name "DATABASE_URL" -}}{{- $ownDSN = true -}}{{- end -}}
{{- if eq .name "ATLAS_BACKUP_ENABLED" -}}
{{- $askedOn = has (toString .value) (list "1" "t" "T" "true" "TRUE" "True") -}}
{{- $askedOff = has (toString .value) (list "0" "f" "F" "false" "FALSE" "False") -}}
{{- end -}}
{{- end -}}
{{- $off := $askedOff -}}
{{- if and $inRange $ownDSN -}}{{- $off = false -}}{{- end -}}
tag: {{ $tag | quote }}
version: {{ $version | quote }}
inRange: {{ $inRange }}
askedOn: {{ $askedOn }}
ownDSN: {{ $ownDSN }}
disabled: {{ $off }}
{{- end -}}

{{/* In-cluster atlas HTTP URL. Also the OAuth issuer (#3295): bootstrap.sh
passes this URL to atlas-cli as --issuer, so the two must be one string. */}}
{{- define "security-atlas.atlasUrl" -}}
{{- printf "http://%s-atlas:8080" (include "security-atlas.fullname" .) -}}
{{- end -}}

{{/* The bootstrap image, used by the migration and bootstrap Jobs. */}}
{{- define "security-atlas.bootstrapImage" -}}
{{- $repo := .Values.bootstrap.image.repository | default (printf "%s-bootstrap" .Values.image.repository) -}}
{{- $tag := .Values.bootstrap.image.tag | default .Values.image.tag | default .Chart.AppVersion -}}
{{- printf "%s/%s:%s" .Values.image.registry $repo $tag -}}
{{- end -}}

{{/*
A pod securityContext with an fsGroup added, for a pod that mounts a volume its
non-root user must write or read. Pass a dict with `context`, `gid` and the
container's securityContext as `user`. An explicit podSecurityContext.fsGroup
wins. With no container securityContext the platform picks the user, so it must
pick the group too (OpenShift refuses one outside the namespace's range).
*/}}
{{- define "security-atlas.fsGroupContext" -}}
{{- $sc := deepCopy .context.Values.podSecurityContext -}}
{{- if and .user (not (hasKey $sc "fsGroup")) -}}
{{- $_ := set $sc "fsGroup" .gid -}}
{{- $_ := set $sc "fsGroupChangePolicy" (get $sc "fsGroupChangePolicy" | default "OnRootMismatch") -}}
{{- end -}}
{{- toYaml $sc -}}
{{- end -}}

{{/*
#3295: a default credential of the chart-rendered Secret. Pass a dict with
`context`, `name` (under .Values.secrets), `key` (in the Secret), `length` and
`keepMin`. An explicit value wins; else the one already in the cluster is kept
if it has `keepMin` characters; else one is generated. A published placeholder
is refused, not replaced: a failed render changes nothing, while a replacement
would rotate a token in use and leave the Secret disagreeing with the account.
With `canDisable`, the value `none` (any case, spaces ignored) renders an empty one, which the server
reads as off, and an empty value in the cluster stays empty.
`lookup` answers empty under `helm template` and --dry-run, so those render a
new value each time.
*/}}
{{- define "security-atlas.credential" -}}
{{- $val := get .context.Values.secrets .name | toString -}}
{{- $none := and .canDisable (eq (lower (trim $val)) "none") -}}
{{- if $none -}}
{{- else if not $val -}}
{{- $have := lookup "v1" "Secret" .context.Release.Namespace (include "security-atlas.secretName" .context) -}}
{{- $old := dig "data" .key "" $have | b64dec -}}
{{- $off := and .canDisable (hasKey (dig "data" (dict) $have) .key) (eq $old "") -}}
{{- if not $off -}}
{{- $val = ternary $old (randAlphaNum .length) (ge (len $old) .keepMin) -}}
{{- end -}}
{{- end -}}
{{- if has $val (list "changeme" "changeme-changeme-changeme-changeme") -}}
{{- fail (printf "secrets.%s is the published placeholder, in your values or in the release's Secret. Set it to a value of your own, or remove it from your values if the Secret does not hold it. This does not change the password of an account that already exists. See the chart README, \"Default credentials\"." .name) -}}
{{- end -}}
{{- if not $none -}}
{{- $val -}}
{{- end -}}
{{- end -}}

{{/*
The BEARER_HASH_KEY of this render, generated at most once: secret.yaml stores
it and the restart checksums are keyed with it, so both must see one value.
.Values is shared by the chart's templates within a render.
*/}}
{{- define "security-atlas.bearerHashKey" -}}
{{- if not (hasKey .Values "renderedBearerHashKey") -}}
{{- $_ := set .Values "renderedBearerHashKey" (include "security-atlas.credential" (dict "context" . "name" "bearerHashKey" "key" "BEARER_HASH_KEY" "length" 64 "keepMin" 32)) -}}
{{- end -}}
{{- .Values.renderedBearerHashKey -}}
{{- end -}}

{{/*
A restart checksum of chart Secret values, for a pod annotation. Keyed with
BEARER_HASH_KEY, so that someone who reads pods but not Secrets cannot test
guesses against it. Pass a dict with `context` and `values`.
*/}}
{{- define "security-atlas.secretChecksum" -}}
{{- printf "%s\n%s" (include "security-atlas.bearerHashKey" .context) (toJson .values) | sha256sum -}}
{{- end -}}

{{/* DSNs of the chart-rendered Secrets (not used with secrets.existingSecret). */}}
{{- define "security-atlas.appDsn" -}}
{{- $pg := .Values.postgres -}}
{{- if ne (toString $pg.appUser) "atlas_app" -}}
{{- fail (printf "postgres.appUser is %q: the server only runs as atlas_app. Remove the override; the migration Job sets the atlas_app password from secrets.postgresAppPassword." (toString $pg.appUser)) -}}
{{- end -}}
{{- printf "postgres://%s:%s@%s:%v/%s?sslmode=%s" $pg.appUser .Values.secrets.postgresAppPassword $pg.host $pg.port $pg.database $pg.sslmode -}}
{{- end -}}

{{- define "security-atlas.migrateDsn" -}}
{{- $pg := .Values.postgres -}}
{{- $auth := $pg.migrateUser -}}
{{- with .Values.secrets.postgresMigratePassword -}}
{{- $auth = printf "%s:%s" $pg.migrateUser . -}}
{{- end -}}
{{- printf "postgres://%s@%s:%v/%s?sslmode=%s" $auth $pg.host $pg.port $pg.database $pg.sslmode -}}
{{- end -}}

{{/*
#3295: "true" when more than one atlas pod can run: replicaCount above 1, or a
HorizontalPodAutoscaler in the cluster that targets the atlas Deployment with
maxReplicas above 1. `lookup` answers empty under `helm template` and
--dry-run, so there only replicaCount counts.
*/}}
{{- define "security-atlas.severalReplicas" -}}
{{- $several := gt (int .Values.atlas.replicaCount) 1 -}}
{{- $name := printf "%s-atlas" (include "security-atlas.fullname" .) -}}
{{- $hpas := lookup "autoscaling/v2" "HorizontalPodAutoscaler" .Release.Namespace "" -}}
{{- range $hpas.items -}}
{{- if and (eq .spec.scaleTargetRef.kind "Deployment") (eq .spec.scaleTargetRef.name $name) (gt (int .spec.maxReplicas) 1) -}}
{{- $several = true -}}
{{- end -}}
{{- end -}}
{{- if $several -}}true{{- end -}}
{{- end -}}

{{/* The Secret the Ingress takes its TLS certificate from; empty means plain
HTTP. */}}
{{- define "security-atlas.ingressTlsSecret" -}}
{{- if .Values.ingress.certManager.enabled -}}
{{- printf "%s-tls" .Values.ingress.host -}}
{{- else -}}
{{- .Values.ingress.tls.existingSecret -}}
{{- end -}}
{{- end -}}
