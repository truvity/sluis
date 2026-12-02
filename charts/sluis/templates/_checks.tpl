{{/*
What the chart holds a config to.

The config is rendered as it stands, so the chart cannot compute a value into
it. What it can do is refuse a config that disagrees with what the chart itself
renders and mounts: a path where the chart mounts nothing, a release name that
is not the one the objects carry, a console address that is not this release's
Service. Each of these used to be set by the chart and could not be wrong; each
is now said in the config and checked here, and each refusal names the value to
write.

Two kinds of check live here and nowhere else:
  - what spans a component's config and the values around it (this file);
  - what is local to one config is the schema's, or the binary's own start-up
    (schemas/config/*.schema.json, internal/config, issuerapp.FromConfig).
*/}}

{{/*
sluis.secretNameFields: every field under a value whose key ends in `Secret`
(a secret's NAME, never its value) and holds a non-empty string, one
`<path>=<name>` per line. Takes (dict "v" <value> "at" <path>).
*/}}
{{- define "sluis.secretNameFields" -}}
{{- $at := .at -}}
{{- if kindIs "map" .v -}}
{{- range $k, $x := .v -}}
{{- if and (hasSuffix "secret" (lower $k)) (kindIs "string" $x) $x }}{{ printf "%s.%s=%s" $at $k $x }}
{{ end -}}
{{ include "sluis.secretNameFields" (dict "v" $x "at" (printf "%s.%s" $at $k)) -}}
{{- end -}}
{{- else if kindIs "slice" .v -}}
{{- range $i, $x := .v -}}
{{ include "sluis.secretNameFields" (dict "v" $x "at" (printf "%s[%d]" $at $i)) -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
sluis.expectPath: a config key names a file or directory the chart
mounts. Takes (dict "key" "config.policy.file" "got" <the config's
value> "want" <where the chart mounts it> "source" "policy"
"present" <whether the chart renders and mounts it>), and "default" true when
leaving the key unset is right because the binary's own default is the mount.

Present: the key must be exactly where the chart mounts it. Absent: the key
must be unset, because it names a file nothing provides.
*/}}
{{- define "sluis.expectPath" -}}
{{- $got := .got | default "" -}}
{{- if and .present (ne $got .want) (not (and .default (eq $got ""))) -}}
{{- fail (printf "%s must be %s, where the chart mounts what %s renders (got %q)" .key .want .source $got) -}}
{{- end -}}
{{- if and (not .present) $got -}}
{{- fail (printf "%s is %q and the chart renders nothing there: set %s, which the chart mounts at %s, or remove the key" .key $got .source .want) -}}
{{- end -}}
{{- end -}}

{{/*
sluis.expectRelease: a config's `release` is the name its objects
carry. Takes (dict "key" "config.release" "root" $ "got" <the config's release>).
*/}}
{{- define "sluis.expectRelease" -}}
{{- $want := include "sluis.fullname" .root -}}
{{- $got := .got | default "sluis" -}}
{{- if ne $got $want -}}
{{- fail (printf "%s must be %q, this release's full name: the Roles, ConfigMaps and Secrets the service and the controllers share are named from it (got %q; unset is sluis; an installation moving from the access-issuer chart sets fullnameOverride to its old full name)" .key $want $got) -}}
{{- end -}}
{{- end -}}

{{/*
sluis.expectAudit: a config that names an audit receiver must say where
the chart mounts the projected token it presents. Without a receiver there is
nothing to present it to, and the key may be unset or left at the default.
Takes (dict "key" "config.audit.tokenFile" "cfg" <the component's config>).
*/}}
{{- define "sluis.expectAudit" -}}
{{- $got := dig "audit" "tokenFile" "" .cfg -}}
{{- if dig "audit" "writer" "" .cfg -}}
{{- include "sluis.expectPath" (dict "key" .key "got" $got "want" "/var/run/audit/token" "source" "audit.token" "present" true) -}}
{{- else if and $got (ne $got "/var/run/audit/token") -}}
{{- fail (printf "%s is %q and no audit receiver is named: set audit.writer, whose token the chart mounts at /var/run/audit/token, or remove the key" .key $got) -}}
{{- end -}}
{{- end -}}

{{/*
sluis.verifyOnlyKeys: what signingKey.verifyOnly[].pem may hold. Only public
keys are published, and the value is rendered into a ConfigMap, so a private key
here would be readable by anyone who reads ConfigMaps: it is refused at render,
before anything is applied. A PEM may hold only PUBLIC KEY and CERTIFICATE
blocks and nothing containing "PRIVATE"; a JWK ({...}) may carry no private
member (d, p, q, dp, dq, qi, k). The binary refuses the same at start.
*/}}
{{- define "sluis.verifyOnlyKeys" -}}
{{- range $i, $k := .Values.signingKey.verifyOnly -}}
{{- $pem := $k.pem | trim -}}
{{- if regexMatch "(?i)private" $pem -}}
{{- fail (printf "signingKey.verifyOnly[%d] mentions a private key: only public keys are published, and a ConfigMap is no place for a private one (if one was ever rendered into a ConfigMap, rotate that key)" $i) -}}
{{- end -}}
{{- if hasPrefix "{" $pem -}}
{{- $jwk := fromJson $pem -}}
{{- range $m := list "d" "p" "q" "dp" "dq" "qi" "k" -}}
{{- if hasKey $jwk $m -}}
{{- fail (printf "signingKey.verifyOnly[%d] is a JWK with a private member %q: publish the public key only" $i $m) -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- $labels := regexFindAll "-----BEGIN [A-Z0-9 ]+-----" $pem -1 -}}
{{- if not $labels -}}
{{- fail (printf "signingKey.verifyOnly[%d] is neither a PEM public key or certificate nor a JWK" $i) -}}
{{- end -}}
{{- range $labels -}}
{{- if not (has . (list "-----BEGIN PUBLIC KEY-----" "-----BEGIN CERTIFICATE-----")) -}}
{{- fail (printf "signingKey.verifyOnly[%d] holds a %s block: only PUBLIC KEY and CERTIFICATE are accepted" $i . ) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
sluis.checks: everything the service's config must agree with.
*/}}
{{- define "sluis.checks" -}}
{{- $c := .Values.config -}}
{{- $_ := required "config.issuerURL is required: it is baked into every token and every relying party's trust" $c.issuerURL -}}
{{- include "sluis.validateLifetimes" . -}}
{{- include "sluis.validateSecretManagers" . -}}
{{- include "sluis.validateTelemetry" . -}}
{{- $_ := include "sluis.port" . -}}
{{- $_ := include "sluis.healthPort" . -}}
{{- include "sluis.expectRelease" (dict "key" "config.release" "root" . "got" $c.release) -}}
{{- include "sluis.expectPath" (dict "key" "config.policy.file" "got" (dig "policy" "file" "" $c) "want" "/var/run/access-issuer/policy/policy.yaml" "source" "policy" "present" true) -}}
{{- $signing := dig "signingKey" dict $c -}}
{{- if include "sluis.remoteSigning" . -}}
{{- /*
  KMS signing: the keys are KMS's, and the chart mounts no key file. The default
  `config.signingKey.file` is the chart's own mount, so the values drop it with
  a null, which Helm reads as "delete the default".
*/ -}}
{{- if $signing.file -}}
{{- fail (printf "config.signingKey.file is %q and signing is KMS (config.signingKey.kmsWrapped, kms or adapters.signing): the chart mounts no key file then, and the two are exclusive. Write `signingKey: {file: null, kmsWrapped: {...}}` under config to drop the chart's default path" $signing.file) -}}
{{- end -}}
{{- if .Values.signingKey.additional -}}
{{- fail "signingKey.additional names file keys cert-manager issues, and signing is KMS (config.signingKey.kmsWrapped, kms or adapters.signing), whose keys and algorithms are KMS's: remove signingKey.additional" -}}
{{- end -}}
{{- if .Values.signingKey.existingSecret -}}
{{- fail "signingKey.existingSecret names a key file to mount, and signing is KMS (config.signingKey.kmsWrapped, kms or adapters.signing): the chart mounts none, remove signingKey.existingSecret" -}}
{{- end -}}
{{- else -}}
{{- include "sluis.expectPath" (dict "key" "config.signingKey.file" "got" $signing.file "want" (printf "/var/run/access-issuer/signing-key/%s" .Values.signingKey.key) "source" "signingKey.key" "present" true) -}}
{{- end -}}
{{- $verifyOnly := dig "verifyOnly" list $signing -}}
{{- if ne (len $verifyOnly) (len .Values.signingKey.verifyOnly) -}}
{{- fail (printf "config.signingKey.verifyOnly names %d keys and signingKey.verifyOnly holds %d: one entry each, in the same order" (len $verifyOnly) (len .Values.signingKey.verifyOnly)) -}}
{{- end -}}
{{- range $i, $entry := $verifyOnly -}}
{{- include "sluis.expectPath" (dict "key" (printf "config.signingKey.verifyOnly[%d].file" $i) "got" $entry.file "want" (printf "/var/run/access-issuer/verify-keys/%d.pem" $i) "source" "signingKey.verifyOnly" "present" true) -}}
{{- end -}}
{{- include "sluis.verifyOnlyKeys" . -}}
{{- $additional := include "sluis.additionalSigningKeyFiles" . -}}
{{- if ne (join "," ($signing.additionalFiles | default list)) $additional -}}
{{- fail (printf "config.signingKey.additionalFiles must be [%s], one file per signingKey.additional entry in the order they are declared (got [%s])" $additional (join ", " ($signing.additionalFiles | default list))) -}}
{{- end -}}
{{- include "sluis.layoutChecks" . -}}
{{- if or (include "sluis.secretFiles" .) (and (include "sluis.documentsMode" .) (eq (dig "secrets" "source" "env" $c) "file")) -}}
{{- $secrets := dig "secrets" dict $c -}}
{{- if or (ne ($secrets.source | default "env") "file") (ne ($secrets.root | default "") "/var/run/sluis/secrets") -}}
{{- fail (printf "config.secrets must be {source: file, root: /var/run/sluis/secrets}, where the chart projects `secrets` and each confidential client's Secret (got source %q, root %q)" ($secrets.source | default "env") ($secrets.root | default "")) -}}
{{- end -}}
{{- $declared := dict -}}
{{- range .Values.secrets -}}
{{- if hasKey $declared .name -}}
{{- fail (printf "secrets: the name %q is declared twice: one Kubernetes Secret key per name, or the projection would list the same file twice" .name) -}}
{{- end -}}
{{- $_ := set $declared .name true -}}
{{- end -}}
{{- if include "sluis.documentsMode" . -}}
{{- $names := dict -}}
{{- range $id, $client := (include "sluis.declaredClients" . | fromYaml) -}}
{{- if $client.secret -}}{{- $_ := set $names $client.secret (printf "policy client %q" $id) -}}{{- end -}}
{{- end -}}
{{- with (dig "oauthClient" "provider" "" $c) -}}
{{- $_ := set $names (printf "providers/google/%s/client-id" .) "config.oauthClient.provider (the Google OAuth client)" -}}
{{- $_ := set $names (printf "providers/google/%s/client-secret" .) "config.oauthClient.provider (the Google OAuth client)" -}}
{{- end -}}
{{- range $line := splitList "\n" (include "sluis.secretNameFields" (dict "v" $c "at" "config")) -}}
{{- if $line -}}{{- $kv := splitn "=" 2 $line -}}{{- $_ := set $names $kv._1 $kv._0 -}}{{- end -}}
{{- end -}}
{{- range $name, $by := $names -}}
{{- if not (hasKey $declared $name) -}}
{{- fail (printf "%s names the secret %q and `secrets` does not declare it: with secrets.source file the chart projects each name from the Kubernetes Secret declared in `secrets` ({name: %s, secretName: <Secret>, key: <key>})" $by $name $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- include "sluis.expectAudit" (dict "key" "config.audit.tokenFile" "cfg" $c) -}}
{{- include "sluis.controllersChecks" . -}}
{{- include "sluis.backupChecks" . -}}
{{- /*
  The OpenBao Secrets adapter (adapters.secrets: openbao) logs in with the same
  projected token and trusts the CA bundle the chart mounts: one
  bundle, one audience. The settings say where the chart mounts them.
*/ -}}
{{- /*
  The private roots the issuer hands a signed-in sluisctl: the config names the
  file, and the chart mounts console.trustRoots' ConfigMap key there.
*/ -}}
{{- include "sluis.expectPath" (dict "key" "config.console.trust.roots" "got" (dig "console" "trust" "roots" "" $c) "want" "/var/run/sluis/trust-roots/roots.pem" "source" "console.trustRoots.configMap" "present" (not (empty .Values.console.trustRoots.configMap))) -}}
{{- $secretsOpenbao := eq (dig "adapters" "secrets" "adapter" "" $c) "openbao" -}}
{{- if $secretsOpenbao -}}
{{- $set := dig "adapters" "secrets" "settings" dict $c -}}
{{- include "sluis.expectPath" (dict "key" "config.adapters.secrets.settings.caFile" "got" $set.caFile "want" "/var/run/access-issuer/openbao-ca/ca.pem" "source" "adapters.openbao.caBundle" "present" (not (empty .Values.adapters.openbao.caBundle))) -}}
{{- include "sluis.expectPath" (dict "key" "config.adapters.secrets.settings.auth.tokenFile" "got" (dig "auth" "tokenFile" "" $set) "want" "/var/run/openbao/token" "source" "adapters.openbao.token.audience" "present" (not (empty .Values.adapters.openbao.token.audience))) -}}
{{- end -}}
{{- /*
  Recovery is the one thing left that asks the API server, and deliberately
  so: on the day everything else is broken it should depend on nothing but
  the cluster. The chart creates the account, so it has to be named, and the
  process has to know it runs in a cluster.
*/ -}}
{{- $recovery := dig "recovery" dict $c -}}
{{- if $recovery.enabled -}}
{{- if not $c.inCluster -}}
{{- fail "config.recovery.enabled needs config.inCluster: true: recovery proves access to the cluster the pod runs in, and without it the service builds no recovery and says so only in its log" -}}
{{- end -}}
{{- if not $recovery.serviceAccount -}}
{{- fail "config.recovery.enabled needs config.recovery.serviceAccount: the account a recovery token is minted for, which the chart creates and binds to nothing" -}}
{{- end -}}
{{- if not $recovery.audience -}}
{{- fail "config.recovery.enabled needs config.recovery.audience: without one, every mounted ServiceAccount token in the cluster would be a proof" -}}
{{- end -}}
{{- end -}}
{{- /*
  The public URLs were built from the route: the browser reaches the console
  at https://<host><mount>, and the admin-consent callback stays at the
  origin ROOT, registered with every corporate tenant. Served over TLS, the
  cookies say so.
*/ -}}
{{- if .Values.route.host -}}
{{- if and (hasKey $c "secureCookies") (not $c.secureCookies) -}}
{{- fail "config.secureCookies: false, and the service is served over TLS at route.host: its session cookies would be sent without the Secure flag" -}}
{{- end -}}
{{- if .Values.console.mount -}}
{{- $root := printf "https://%s" .Values.route.host -}}
{{- if ne ($c.publicRootURL | default "") $root -}}
{{- fail (printf "config.publicRootURL must be %s, the origin route.host serves: the admin-consent callback is registered at the origin root (got %q)" $root ($c.publicRootURL | default "")) -}}
{{- end -}}
{{- $public := printf "%s%s" $root (include "sluis.consoleMount" .) -}}
{{- if ne ($c.publicURL | default "") $public -}}
{{- fail (printf "config.publicURL must be %s, where a browser reaches the console: route.host plus console.mount (got %q)" $public ($c.publicURL | default "")) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
sluis.controllerChecks: what a controller's section of the config must agree
with. The release, the policy and the audit token are the service's own and are
held by sluis.checks above. Takes (dict "root" $ "kind" "github" "dir" "github-roster").
*/}}
{{- define "sluis.controllerChecks" -}}
{{- $root := .root -}}
{{- $name := printf "config.controllers.%s" .kind -}}
{{- $c := get (dig "controllers" dict $root.Values.config) .kind -}}
{{- $dir := .dir -}}
{{- if not $root.Values.exchange.clusters -}}
{{- fail (printf "%s needs exchange.clusters to name this cluster: the service verifies the controller's ServiceAccount token against that key set, and with no row it verifies nothing" $name) -}}
{{- end -}}
{{- if not (include "sluis.consoleMount" $root) -}}
{{- fail (printf "%s needs console.mount: the controller reads the console's API, and with no mount there is none" $name) -}}
{{- end -}}
{{- $want := printf "http://%s.%s.svc:%s%s" (include "sluis.fullname" $root) $root.Release.Namespace (include "sluis.port" $root) (include "sluis.consoleMount" $root) -}}
{{- if not $c.consoleURL -}}
{{- fail (printf "%s.consoleURL is required: who holds a group is the console's to answer; write %s, this release's own Service" $name $want) -}}
{{- end -}}
{{- if ne (trimSuffix "/" $c.consoleURL) $want -}}
{{- fail (printf "%s.consoleURL must be %s, the console this release serves (got %q)" $name $want $c.consoleURL) -}}
{{- end -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.tokenFile" $name) "got" $c.tokenFile "want" (printf "/var/run/secrets/%s/token" $dir) "source" "the projected ServiceAccount token" "present" true "default" true) -}}
{{- if eq .kind "github" -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.appsDir" $name) "got" $c.appsDir "want" "/var/run/github-roster/apps" "source" "the apps Secret" "present" true "default" true) -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.recordsDir" $name) "got" $c.recordsDir "want" "/var/run/github-roster/records" "source" "the records ConfigMap" "present" true "default" true) -}}
{{- /*
  The controller refuses to start when the policy document's
  controllers.github.enabledOrgs names an organisation its github table does
  not bind. The policy is inline in values, so say so here, at render time,
  before the rollout stops the running pod.
*/ -}}
{{- $bound := dig "github" dict $root.Values.policy -}}
{{- range dig "controllers" "github" "enabledOrgs" list $root.Values.policy -}}
{{- if not (hasKey $bound .) -}}
{{- fail (printf "policy.controllers.github.enabledOrgs names %q, which policy.github does not bind: remove it from enabledOrgs, or bind the organisation in the policy" .) -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.credentialsDir" $name) "got" $c.credentialsDir "want" "/var/run/slack-roster/credentials" "source" "the credentials Secret" "present" true "default" true) -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.recordsDir" $name) "got" $c.recordsDir "want" "/var/run/slack-roster/workspaces" "source" "the records ConfigMap" "present" true "default" true) -}}
{{- $bound := dig "slack" "workspaces" dict $root.Values.policy -}}
{{- range dig "controllers" "slack" "enabledWorkspaces" list $root.Values.policy -}}
{{- if not (hasKey $bound .) -}}
{{- fail (printf "policy.controllers.slack.enabledWorkspaces names %q, which policy.slack.workspaces does not declare: remove it from enabledWorkspaces, or declare the workspace in the policy" .) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
sluis.controllersChecks: what the controllers the config names, as a whole,
must agree with. More than one replica is safe only when the tick leases are
shared: a lease is exclusive across pods only when the State that holds it is.
With the `legacy` adapter a controller keeps its leases in its own memory, so
two replicas would each act on every target and make every change twice
(duplicate invitations and removals, which the platform answers with an error
that reads as a failure). Only `ports.adapter: dynamodb` shares them.
*/}}
{{- define "sluis.controllersChecks" -}}
{{- $root := . -}}
{{- $any := false -}}
{{- range $kind, $dir := dict "github" "github-roster" "slack" "slack-roster" -}}
{{- if include "sluis.controllerOn" (dict "root" $root "kind" $kind) -}}
{{- $any = true -}}
{{- include "sluis.controllerChecks" (dict "root" $root "kind" $kind "dir" $dir) -}}
{{- end -}}
{{- end -}}
{{- $adapter := include "sluis.stateAdapter" $root -}}
{{- /* A controller's replicas are its module's, not the issuer's; in documents mode the issuer runs them. */ -}}
{{- $replicas := 1 -}}
{{- $what := "modules.<controller>.replicas" -}}
{{- if include "sluis.documentsMode" $root -}}
{{- $replicas = int $root.Values.replicaCount -}}
{{- $what = "replicaCount" -}}
{{- else -}}
{{- range $kind := list "github" "slack" -}}
{{- $replicas = max $replicas (int (dig "replicas" 1 (get $root.Values.modules $kind) | default 1)) -}}
{{- end -}}
{{- end -}}
{{- if and $any (gt $replicas 1) (not (has $adapter (list "dynamodb"))) -}}
{{- fail (printf "%s is %d and config.controllers runs a controller in every replica, which needs the tick leases in a State every replica shares: set config.ports.adapter (or adapters.state, or preset k8s-aws) to dynamodb (it is %q, which keeps the leases in each pod's own memory, so every replica would act on every target and make each change twice). Keep it at 1 otherwise" $what $replicas $adapter) -}}
{{- end -}}
{{- end -}}

{{/*
sluis.outlineChecks: what the Outline module's document must agree with, as
sluis.controllerChecks holds a controller's section. The chart writes the
console's address and the policy's path when the document leaves them unset;
a value given must be the one the chart would write. Takes the root.
*/}}
{{- define "sluis.outlineChecks" -}}
{{- $root := . -}}
{{- $name := "modules.outline.config" -}}
{{- $c := dig "config" dict $root.Values.modules.outline -}}
{{- if not $root.Values.exchange.clusters -}}
{{- fail "modules.outline.enabled is true and exchange.clusters is empty: the console verifies the module's ServiceAccount token against this cluster's key set, and with no row it verifies nothing" -}}
{{- end -}}
{{- if not (include "sluis.consoleMount" $root) -}}
{{- fail "modules.outline.enabled is true and console.mount is empty: the module reads the console's API, and with no mount there is none" -}}
{{- end -}}
{{- $want := printf "http://%s.%s.svc:%s%s" (include "sluis.fullname" $root) $root.Release.Namespace (include "sluis.port" $root) (include "sluis.consoleMount" $root) -}}
{{- if and $c.consoleURL (ne (trimSuffix "/" $c.consoleURL) $want) -}}
{{- fail (printf "%s.consoleURL must be %s, the console this release serves (got %q); unset, the chart writes it" $name $want $c.consoleURL) -}}
{{- end -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.tokenFile" $name) "got" $c.tokenFile "want" "/var/run/secrets/outline-roster/token" "source" "the projected ServiceAccount token" "present" true "default" true) -}}
{{- include "sluis.expectPath" (dict "key" (printf "%s.policy.file" $name) "got" (dig "policy" "file" "" $c) "want" "/var/run/access-issuer/policy/policy.yaml" "source" "policy" "present" true "default" true) -}}
{{- end -}}

{{/*
sluis.validateTelemetry: what `telemetry.otlp` may say. The endpoint is
an http(s) URL with a host; `extraEnv` holds other OTEL_* variables only, and
never the endpoint, which has a value of its own so that one place sets it.
*/}}
{{- define "sluis.validateTelemetry" -}}
{{- $t := .Values.telemetry | default dict -}}
{{- $o := $t.otlp | default dict -}}
{{- $endpoint := $o.endpoint | default "" -}}
{{- if and $endpoint (not (regexMatch "^https?://[^/?#[:space:]]+" $endpoint)) -}}
{{- fail (printf "telemetry.otlp.endpoint must be an http(s) URL naming the collector or gateway, such as http://gateway.observability.svc:4318 (got %q)" $endpoint) -}}
{{- end -}}
{{- range $name, $_ := ($o.extraEnv | default dict) -}}
{{- if eq $name "OTEL_EXPORTER_OTLP_ENDPOINT" -}}
{{- fail "telemetry.otlp.extraEnv must not carry OTEL_EXPORTER_OTLP_ENDPOINT: set telemetry.otlp.endpoint, which is where the chart takes it from" -}}
{{- end -}}
{{- if not (hasPrefix "OTEL_" $name) -}}
{{- fail (printf "telemetry.otlp.extraEnv holds OpenTelemetry SDK variables only: %q does not start with OTEL_ (a secret reaches a pod through secretEnv, the rest through config)" $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
sluis.layoutChecks: layout v5 is the only one (docs/decisions/0072; v4 was
removed in v1.77.1): secrets on the ssm source say so, layout v5 and its tables
go together, and its secrets are in SSM: a Secret the chart would project is
never read.
*/}}
{{- define "sluis.layoutChecks" -}}
{{- $c := .Values.config -}}
{{- $layout := dig "secrets" "layout" "" $c -}}
{{- $tables := dig "ports" "dynamodb" "tables" dict $c -}}
{{- if and (eq (dig "secrets" "source" "" $c) "ssm") (ne $layout "v5") -}}
{{- fail (printf "config.secrets.source is ssm and config.secrets.layout is %q: layout v5 is the only one (v4 was removed in v1.77.1), so set `secrets: {source: ssm, root: <root>, layout: v5}`" $layout) -}}
{{- end -}}
{{- if and (eq $layout "v5") (not $tables) (not (dig "adapters" "state" "adapter" "" $c)) -}}
{{- fail "config.secrets.layout is v5 and config.ports.dynamodb.tables is not set: layout v5 keeps one DynamoDB table per module, so name them (the library default is sluis-<instance>-<module>), or remove layout" -}}
{{- end -}}
{{- if and (eq $layout "v5") .Values.secrets -}}
{{- fail "config.secrets.layout is v5, which reads secrets from SSM, and `secrets` projects Secrets as files the service would never read: remove `secrets`" -}}
{{- end -}}
{{- end -}}

{{/*
sluis.backupChecks: what the backup module's document must agree with, once the
CronJob or the restore Job is asked for. The module is layout v5 only; the
document names where the archive goes; the role is the CronJob's or the Job's,
never the document's, because a CronJob must not be able to restore.
*/}}
{{- define "sluis.backupChecks" -}}
{{- $b := .Values.backup -}}
{{- $r := .Values.restore -}}
{{- if or $b.enabled $r.enabled -}}
{{- $c := $b.config | default dict -}}
{{- if not $c -}}
{{- fail "backup.enabled or restore.enabled is set and backup.config is empty: it is the sluis-backup/v1 document (backup.target, backup.recipients, secrets, ports), see charts/sluis/examples/backup-v5.yaml" -}}
{{- end -}}
{{- if not (dig "backup" "target" "bucket" "" $c) -}}
{{- fail "backup.config.backup.target.bucket is required: the archive bucket, which the backup writes to and the restore reads from" -}}
{{- end -}}
{{- if and $b.enabled (not (dig "backup" "recipients" list $c)) -}}
{{- fail "backup.config needs backup.recipients: the age public keys (age1...) every backup is encrypted to" -}}
{{- end -}}
{{- if ne (dig "backup" "role" "backup" $c) "backup" -}}
{{- fail "backup.config.backup.role must be unset: the CronJob is the backup role and restore.enabled renders the restore Job, so a CronJob cannot restore" -}}
{{- end -}}
{{- if ne (dig "secrets" "layout" "" $c) "v5" -}}
{{- fail "backup.config.secrets.layout must be v5 (with source: ssm and a root): the backup module reads layout v5 only" -}}
{{- end -}}
{{- if not (dig "ports" "dynamodb" "tables" dict $c) -}}
{{- fail "backup.config.ports.dynamodb.tables is required: the backup reads every module's own table and writes its own" -}}
{{- end -}}
{{- include "sluis.expectAudit" (dict "key" "backup.config.audit.tokenFile" "cfg" $c) -}}
{{- end -}}
{{- if $r.enabled -}}
{{- if and $r.backupId $r.resume -}}
{{- fail "restore.backupId and restore.resume are both set: a restore either starts a backup or continues the one that paused" -}}
{{- end -}}
{{- if not (or $r.backupId $r.resume) -}}
{{- fail "restore.enabled needs restore.backupId (see `sluis backup list`) or restore.resume: true" -}}
{{- end -}}
{{- if and $r.backupId (not (regexMatch "^[0-9]{8}T[0-9]{6}Z-[0-9a-f]+$" $r.backupId)) -}}
{{- fail (printf "restore.backupId %q is not a backup id (20261010T020000Z-3fa9c1): `sluis backup list` prints them" $r.backupId) -}}
{{- end -}}
{{- if and $r.backupId (not $r.confirm) -}}
{{- fail "restore.confirm is required: a restore overwrites a live installation, so write the installation's name (backup.config.instance)" -}}
{{- end -}}
{{- $instance := dig "instance" "" ($b.config | default dict) -}}
{{- if and $r.confirm $instance (ne $r.confirm $instance) -}}
{{- fail (printf "restore.confirm is %q and backup.config.instance is %q: the restore is for the installation named there" $r.confirm $instance) -}}
{{- end -}}
{{- end -}}
{{- end -}}
