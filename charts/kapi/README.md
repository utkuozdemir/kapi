# kapi

Multi-user gateway for local LLMs, with a queue, access levels and budgets.

## Installing

You can add upstreams, users and clients in the admin UI, or set them in the values under `config.upstreams`, `config.users` and `config.clients`. Changes in the UI need `persistence.enabled`, otherwise a restart loses them. See [`examples/helm-values.yaml`](https://github.com/utkuozdemir/kapi/blob/main/examples/helm-values.yaml).

If the GHCR package is private, authenticate first with `helm registry login ghcr.io`.

```bash
helm upgrade --install kapi oci://ghcr.io/utkuozdemir/charts/kapi \
  --namespace kapi --create-namespace \
  -f values.yaml
```

## Listener architecture

`kapi` splits traffic across up to three dedicated Services so public inference never exposes the loginless admin UI:

- **Proxy (`service.proxyPort`, default `8080`):** API-key inference routes (`/v1/*`, `/openai/v1/*`, `/healthz`). Ignores identity headers.
- **Trusted-header proxy (`service.trustedProxyPort`, default `8081`):** Enabled only when `config.trusted_proxy_listen` and `config.trusted_header` are set. Serves header-authenticated inference and the member self-service portal.
- **Admin (`service.adminPort`, default `9090`):** Loginless admin UI, Control API (`/api/v1`), optional `/mcp`, and Prometheus `/metrics`.

When exposing `trusted_proxy_listen` in-cluster, enable `networkPolicy.enabled: true` and allow ingress on `trustedProxy.from` only from your authenticating reverse proxy pod. Similarly, restrict `admin.from` to trusted networks and your Prometheus scraper.

## Secrets and configuration

Pass API keys and upstream credentials via `envFrom` referencing a Kubernetes Secret (for example `KAPI_UPSTREAMS__<id>__API_KEY` and `KAPI_CLIENTS__<id>__KEY`). See [configuration reference](https://github.com/utkuozdemir/kapi/blob/main/docs/CONFIGURE.md) for all config keys and environment variable mappings.

## Persistence

`kapi` runs as a single replica with `strategy.type: Recreate` because `state.yaml` and the optional embedded SQLite database (`storage.path: /data/events.db`) are owned by one process. Disable `persistence.enabled` for stateless deployments or set `persistence.existingClaim` to reuse a pre-created PVC.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| affinity | object | `{}` | Affinity rules for scheduling. |
| commonAnnotations | object | `{}` | Additional annotations applied to every rendered resource. |
| commonLabels | object | `{}` | Additional labels applied to every rendered resource. |
| config | object | `{"admin_listen":":9090","clients":{},"policy":{"default_member_access":"deny"},"proxy_listen":":8080","state_file":"/data/state.yaml","storage":{"path":"/data/events.db","retention":"30d"},"users":{}}` | Configuration rendered into `config.yaml` when `existingConfigMap` is empty. See <https://github.com/utkuozdemir/kapi/blob/main/docs/CONFIGURE.md> for all keys. |
| env | list | `[]` | Extra environment variables added to the `kapi` container. |
| envFrom | list | `[]` | Extra `envFrom` entries (for example Secrets holding API keys like `KAPI_UPSTREAMS__<id>__API_KEY`). |
| existingConfigMap | string | `""` | Existing ConfigMap name containing `config.yaml`. When set, skips rendering a ConfigMap. Keep `config.*_listen` matching the external ConfigMap so Services, probes, and NetworkPolicy stay in sync. |
| extraArgs | list | `[]` | Additional CLI arguments passed to `kapi`. |
| extraObjects | list | `[]` | Extra Kubernetes manifests rendered through `tpl` alongside the chart resources. |
| extraVolumeMounts | list | `[]` | Extra volume mounts added to the `kapi` container. |
| extraVolumes | list | `[]` | Extra volumes added to the pod. |
| fullnameOverride | string | `""` | Override the full release name used in resource names. |
| httpRoute.admin.annotations | object | `{}` | Annotations for the admin HTTPRoute. |
| httpRoute.admin.enabled | bool | `false` | Enable Gateway API HTTPRoute for the admin Service. |
| httpRoute.admin.hostnames | list | `[]` | Hostnames matched by the admin HTTPRoute. |
| httpRoute.admin.parentRefs | list | `[]` | Gateway API parentRefs for the admin HTTPRoute. |
| httpRoute.admin.rules | list | `[]` | Custom Gateway API rules. Defaults to routing `/` to the admin Service. |
| httpRoute.proxy.annotations | object | `{}` | Annotations for the proxy HTTPRoute. |
| httpRoute.proxy.enabled | bool | `false` | Enable Gateway API HTTPRoute for the proxy Service. |
| httpRoute.proxy.hostnames | list | `[]` | Hostnames matched by the proxy HTTPRoute. |
| httpRoute.proxy.parentRefs | list | `[]` | Gateway API parentRefs for the proxy HTTPRoute. |
| httpRoute.proxy.rules | list | `[]` | Custom Gateway API rules. Defaults to routing `/` to the proxy Service. |
| httpRoute.trustedProxy.annotations | object | `{}` | Annotations for the trusted-proxy HTTPRoute. |
| httpRoute.trustedProxy.enabled | bool | `false` | Enable Gateway API HTTPRoute for the trusted-proxy Service. |
| httpRoute.trustedProxy.hostnames | list | `[]` | Hostnames matched by the trusted-proxy HTTPRoute. |
| httpRoute.trustedProxy.parentRefs | list | `[]` | Gateway API parentRefs for the trusted-proxy HTTPRoute. |
| httpRoute.trustedProxy.rules | list | `[]` | Custom Gateway API rules. Defaults to routing `/` to the trusted-proxy Service. |
| image.digest | string | `""` | Optional image digest (for example `sha256:...`). When set, overrides `image.tag`. |
| image.pullPolicy | string | `"IfNotPresent"` | Container image pull policy. |
| image.repository | string | `"ghcr.io/utkuozdemir/kapi"` | Container image repository. |
| image.tag | string | `""` | Image tag. Defaults to Chart.appVersion when empty. |
| imagePullSecrets | list | `[]` | Optional list of imagePullSecrets for pulling from private registries. |
| ingress.admin.annotations | object | `{}` | Annotations for the admin Ingress. |
| ingress.admin.className | string | `""` | IngressClass name for the admin Ingress. |
| ingress.admin.enabled | bool | `false` | Enable Ingress for the admin UI (restrict to trusted networks). |
| ingress.admin.hosts | list | `[]` | Hostnames routed to the admin Service. |
| ingress.admin.tls | list | `[]` | TLS configuration for the admin Ingress. |
| ingress.proxy.annotations | object | `{}` | Annotations for the proxy Ingress. |
| ingress.proxy.className | string | `""` | IngressClass name for the proxy Ingress. |
| ingress.proxy.enabled | bool | `false` | Enable Ingress for the API-key inference proxy. |
| ingress.proxy.hosts | list | `[]` | Hostnames routed to the proxy Service. |
| ingress.proxy.tls | list | `[]` | TLS configuration for the proxy Ingress. |
| ingress.trustedProxy.annotations | object | `{}` | Annotations for the trusted-proxy Ingress. |
| ingress.trustedProxy.className | string | `""` | IngressClass name for the trusted-proxy Ingress. |
| ingress.trustedProxy.enabled | bool | `false` | Enable Ingress for the trusted-header proxy and member portal. The ingress controller must authenticate users and overwrite `config.trusted_header`. |
| ingress.trustedProxy.hosts | list | `[]` | Hostnames routed to the trusted-proxy Service. |
| ingress.trustedProxy.tls | list | `[]` | TLS configuration for the trusted-proxy Ingress. |
| livenessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/healthz","port":"admin"},"initialDelaySeconds":5,"periodSeconds":15,"timeoutSeconds":3}` | Liveness probe configuration for the `kapi` container. |
| nameOverride | string | `""` | Override the chart name used in labels and resource names. |
| networkPolicy.admin.from | list | `[]` | Allowed ingress `from` peers for the admin/metrics port. Empty denies all ingress when enabled. |
| networkPolicy.egress | list | `[]` | Optional egress rules (used when `Egress` is listed in `policyTypes`). |
| networkPolicy.enabled | bool | `false` | Create a NetworkPolicy isolating the proxy, trusted-proxy, and admin ports. |
| networkPolicy.policyTypes | list | `["Ingress"]` | Policy types enforced by the NetworkPolicy. |
| networkPolicy.proxy.from | list | `[]` | Allowed ingress `from` peers for the proxy port. Empty allows all sources. |
| networkPolicy.trustedProxy.from | list | `[]` | Allowed ingress `from` peers for the trusted-proxy port. Empty denies all ingress when enabled. |
| nodeSelector | object | `{}` | Node selector constraints for scheduling. |
| persistence.accessModes | list | `["ReadWriteOnce"]` | Access modes for the created PersistentVolumeClaim. |
| persistence.annotations | object | `{}` | Annotations added to the created PersistentVolumeClaim. |
| persistence.enabled | bool | `true` | Persist `/data` (`state.yaml` and optional `events.db`) on a PersistentVolumeClaim. |
| persistence.existingClaim | string | `""` | Existing PersistentVolumeClaim name to reuse instead of creating one. |
| persistence.size | string | `"1Gi"` | Requested storage size for the created PersistentVolumeClaim. |
| persistence.storageClassName | string | `""` | StorageClass name for the created PersistentVolumeClaim. Empty uses the cluster default. |
| podAnnotations | object | `{}` | Additional annotations added to the pod template. |
| podDisruptionBudget.enabled | bool | `false` | Enable a PodDisruptionBudget for the Deployment. |
| podDisruptionBudget.maxUnavailable | string | `nil` | Maximum unavailable pods (integer or percentage string). |
| podDisruptionBudget.minAvailable | string | `nil` | Minimum available pods (integer or percentage string). |
| podLabels | object | `{}` | Additional labels added to the pod template. |
| podSecurityContext | object | `{"fsGroup":65532,"runAsGroup":65532,"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}` | Pod-level security context. |
| priorityClassName | string | `""` | Optional PriorityClass name for the pod. |
| readinessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/healthz","port":"admin"},"initialDelaySeconds":2,"periodSeconds":10,"timeoutSeconds":3}` | Readiness probe configuration for the `kapi` container. |
| resources | object | `{"limits":{"memory":"512Mi"},"requests":{"cpu":"20m","memory":"32Mi"}}` | Container resource requests and limits. |
| runtimeClassName | string | `""` | Optional RuntimeClass name for the pod. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}` | Container-level security context. |
| service.adminPort | int | `9090` | Service port for the admin UI, Control API, MCP, and `/metrics`. |
| service.annotations | object | `{}` | Annotations added to all rendered Services. |
| service.proxyPort | int | `8080` | Service port for the API-key inference proxy. |
| service.trustedProxyPort | int | `8081` | Service port for the optional trusted-header proxy and member portal. |
| service.type | string | `"ClusterIP"` | Kubernetes Service type for the API-key inference proxy Service. Admin and trusted-proxy Services stay ClusterIP. |
| serviceAccount.annotations | object | `{}` | Annotations added to the ServiceAccount. |
| serviceAccount.automount | bool | `false` | Mount the ServiceAccount API token into the pod. |
| serviceAccount.create | bool | `true` | Create a dedicated ServiceAccount for the pod. |
| serviceAccount.name | string | `""` | Explicit ServiceAccount name. Generated when empty and `serviceAccount.create` is true. |
| serviceMonitor.enabled | bool | `false` | Create a Prometheus Operator ServiceMonitor scraping `/metrics` on the admin port. |
| serviceMonitor.interval | string | `"15s"` | Scrape interval. |
| serviceMonitor.labels | object | `{}` | Additional labels added to the ServiceMonitor. |
| serviceMonitor.metricRelabelings | list | `[]` | Optional metricRelabelings applied after scraping. |
| serviceMonitor.namespace | string | `""` | Optional namespace override for the ServiceMonitor. |
| serviceMonitor.relabelings | list | `[]` | Optional relabelings applied before scraping. |
| serviceMonitor.scrapeTimeout | string | `""` | Optional scrape timeout. |
| terminationGracePeriodSeconds | int | `60` | Pod termination grace period in seconds. |
| timezone | string | `"UTC"` | Container timezone environment variable (`TZ`). |
| tolerations | list | `[]` | Tolerations for scheduling. |
| topologySpreadConstraints | list | `[]` | Topology spread constraints for scheduling. |
