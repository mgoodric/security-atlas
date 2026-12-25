# security-atlas observability backplane

OTel Collector + Prometheus + Tempo + Grafana data-source provisioning + a starter dashboard. Sits alongside the existing Loki + Promtail + Grafana stack (which handles logs end-to-end today). Brings up metrics + traces once atlas is connected to it.

## Three signals, three statuses

| Signal      | Status                                                                                                                                                                                  | Receives via                                                           |
| ----------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| **Logs**    | Working today (Promtail → Loki → Grafana). Atlas's `slog` output → stderr → docker logs is auto-discovered by Promtail's `docker_sd_configs` and shipped to Loki at `GrafanaLoki:3100`. | Existing Loki                                                          |
| **Metrics** | Working — slice 121 wires the atlas OTel SDK (HTTP / DB / NATS / Go runtime). Off until atlas is [connected to the collector](#connect-atlas-to-the-collector).                         | OTel Collector `:4317` → Prometheus exporter `:8889` → Prometheus pull |
| **Traces**  | Working — same slice 121 wires producer + consumer spans for the HTTP → NATS → DB hot path with W3C trace-context propagation end-to-end.                                               | OTel Collector `:4317` → Tempo OTLP `:4317`                            |

## Bundle contents

| File                                      | Purpose                                                                                                                                                                      |
| ----------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `docker-compose.yml`                      | Three services — `otel-collector`, `prometheus`, `tempo`. Joins existing `personal-ai` network.                                                                              |
| `otel-collector-config.yaml`              | OTLP receiver → batch+memory-limiter+resource processors → `otlp/tempo` (traces) + `prometheus` (metrics). Logs pipeline intentionally absent.                               |
| `prometheus.yml`                          | Single-node config. Scrapes the collector's metrics exporter at `otel-collector:8889`, its own `:9090`, and the collector's internal telemetry at `:8888`. 30-day retention. |
| `tempo.yaml`                              | Single-node Tempo with local filesystem backend, 7-day retention, OTLP receiver. No metrics-generator, so Grafana shows no service map.                                      |
| `atlas-network.yml`                       | Override for the self-host bundle: adds the atlas service to the `personal-ai` network.                                                                                      |
| `grafana-datasources.yaml`                | Provisioning file for Grafana — three data sources (Prometheus, Tempo, Loki) with trace-to-logs + trace-to-metrics + exemplar links to Tempo.                                |
| `dashboards/security-atlas-overview.json` | Starter dashboard. Sections for logs (via Loki), metrics, Go runtime and traces. Importable via Grafana UI → Dashboards → Import.                                            |

## Run it as an example (a fresh setup of your own)

This compose file is an example for a new setup. Do not copy these files into the folder of a monitoring stack that is maintained elsewhere: that stack applies its own files, and yours would replace them until its next apply.

Give the example its own folder and its own project name, from the root of this repo:

```bash
# 1. A folder of its own
EXAMPLE_DIR="$HOME/atlas-observability-example"
mkdir -p "$EXAMPLE_DIR"
cp deploy/observability/docker-compose.yml \
   deploy/observability/otel-collector-config.yaml \
   deploy/observability/prometheus.yml \
   deploy/observability/tempo.yaml \
   deploy/observability/grafana-datasources.yaml \
   "$EXAMPLE_DIR/"

# 2. The compose file expects this network to exist
docker network inspect personal-ai >/dev/null 2>&1 || docker network create personal-ai

# 3. Bring up the stack under its own project name
# (the parentheses keep your shell in the repo root)
(cd "$EXAMPLE_DIR" && docker compose -p atlas-observability-example up -d)

# 4. Verify, on the Docker host
curl -s http://localhost:13133/ | head -1     # OTel Collector health
curl -s http://localhost:9090/-/ready         # Prometheus
curl -s http://localhost:3200/ready           # Tempo (ready after about 30s)
```

The `otel-collector` container has no Docker healthcheck, because its image holds only the collector binary. The `13133` check above is how to tell it is up.

The folder and project name do not isolate everything. The container names (`otel-collector`, `prometheus`, `tempo`) and the published ports are fixed in the compose file, so it cannot run beside another stack that uses them. The ports are published on every interface of the Docker host, with no authentication, so run it only on a network you trust.

If you already run this file under its old project name, keep using `-p security-atlas-observability` in every command, or you start with new, empty volumes.

If you also run your own Grafana on that network:

- Copy `grafana-datasources.yaml` to `provisioning/datasources/security-atlas.yaml` in its folder, then restart it. Don't overwrite a file that is already there.
- Import `dashboards/security-atlas-overview.json` (Dashboards → New → Import).

## Connect atlas to the collector

The atlas bundle (`deploy/docker/`) runs on its own networks, so `otel-collector` does not resolve from its `atlas` container. `atlas-network.yml` adds the example's network to it. Containers on that network can then reach `atlas` directly, on the ports the bundle already publishes (`8080` and `50051`).

1. Bring up the example above, and set up `deploy/docker/.env` as [`docs/SELF_HOSTING.md`](../../docs/SELF_HOSTING.md) describes.
2. Add to `deploy/docker/.env`:

   ```bash
   OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4317
   # For the check below only. atlas keeps 10% of traces by default, so
   # once you have seen a trace, remove this line and run step 4 again.
   OTEL_TRACES_SAMPLER_ARG=1
   ```

3. If you updated the checkout to get `atlas-network.yml`, first upgrade the bundle as the [upgrade guide](../../docs-site/docs/upgrade.md) describes, backup included. The command below does not rebuild the images, but it does run the checkout's migrations.

4. From the root of this repo, start or recreate atlas with both files:

   ```bash
   docker compose -f deploy/docker/docker-compose.yml \
     -f deploy/observability/atlas-network.yml up -d atlas
   ```

Pass both `-f` files to every later `up`. Without the second one, atlas is recreated off the `personal-ai` network and sends nothing. If you already layer other override files on the bundle, keep them and add this one. Two usual commands leave it out:

- `just self-host-up`. Run the step 4 command again after it.
- The `atlas_compose` function in the [upgrade guide](../../docs-site/docs/upgrade.md). Add `-f deploy/observability/atlas-network.yml` after its first `-f`.

The `personal-ai` network should not hold other containers named like the bundle's own services (`postgres`, `nats`, `minio`, `oscal-bridge`, `atlas`), because atlas could then resolve those names to them.

## Verify logs end-to-end (Phase A — works today)

The log panels, the queries below and the trace-to-logs link select on a `container` label holding the container's name without its leading `/`. The example ships no log shipper, so yours has to set it. In Promtail, under `docker_sd_configs`:

```yaml
relabel_configs:
  - source_labels: [__meta_docker_container_name]
    regex: "/(.*)"
    target_label: container
```

With that label, the logs side works through your existing Loki + Promtail stack. The `container` values below are the names Compose gives the bundle's containers (`security-atlas-<service>-1`). In Grafana → Explore → Loki:

```logql
# All atlas-related log volume by container
sum by (container) (rate({container=~"security-atlas-.*"}[5m]))

# Errors across the stack
{container=~"security-atlas-.*"} |~ "level=ERROR| ERROR |error:|panic:"

# Atlas startup sequence (NATS, pgx pool, listeners)
{container="security-atlas-atlas-1"} |~ "atlas: "

# Bootstrap success markers (one-shot completions)
{container="security-atlas-atlas-bootstrap-1"} |~ "bootstrap complete"

# Refused gRPC calls and authorization or audit failures. A request refused by
# the role check is not logged: it is a row in the decision_audit_log table.
{container="security-atlas-atlas-1"} |~ "grpc call refused|authz decide|audit write failed|audit-sink: "

# Lines that name a tenant (atlas uses both keys)
{container="security-atlas-atlas-1"} | logfmt | tenant_id!="" or tenant!=""
```

atlas writes to stderr in two shapes: `key=value` lines with `level=`, and plain `2006/01/02 15:04:05 ERROR ...` lines without it. That is why the error query matches both, and `logfmt` reads the level only from the first shape. A query for an event that has not happened returns nothing.

## Verify metrics + traces

After [connecting atlas](#connect-atlas-to-the-collector), run these from the root of this repo. They assume atlas on its default port `8080`, and `jq` installed.

```bash
# 1. The startup line that says OTel is on
docker compose -f deploy/docker/docker-compose.yml logs atlas | grep "opentelemetry:"

# 2. Drive some traffic. No sign-in is needed: atlas records a metric and a
# trace for a refused request too.
for i in $(seq 1 20); do
    curl -s -o /dev/null -w '%{http_code}\n' http://localhost:8080/v1/anchors
    sleep 0.5
done

# 3. Wait for the next export and scrape, 15s each
sleep 45

# 4. The metric, in Prometheus
curl -sG http://localhost:9090/api/v1/query --data-urlencode 'query=http_server_request_duration_seconds_count{service_name="security-atlas"}' | jq

# 5. The traces, in Tempo
curl -s 'http://localhost:3200/api/search?tags=service.name%3Dsecurity-atlas&limit=5' | jq

# 6. Every scrape target should be "up", including the one for the collector itself
curl -s http://localhost:9090/api/v1/targets | jq -r '.data.activeTargets[] | "\(.labels.job) \(.health)"'
```

With your own Grafana: Explore → Tempo → search for `service.name=security-atlas`.

## Operational notes

### Why no Watchtower labels?

All three services are stateful — Prometheus has TSDB files, Tempo has WAL + blocks, OTel Collector buffers spans in memory. A blind Watchtower upgrade can hit a config-format breaking change (OTel Collector minor versions have done this) and silently stop receiving telemetry. **Upgrade manually after reading release notes.**

### Why is Tempo running as user `0:0`?

Tempo's image's default user often hits `EACCES` writing to `/var/tempo` on first boot when the volume is fresh. Running as root fixes this for the homelab. For a production deployment, pre-create the volume with correct ownership and drop the `user:` override.

### Memory expectations

Bound at roughly:

- OTel Collector: 512 MB hard limit (`memory_limiter.limit_mib`)
- Prometheus: ~500 MB-1 GB depending on cardinality (single-tenant homelab → low end). This includes exemplar storage, see below
- Tempo: ~300-600 MB depending on trace volume

Total ~1.5-2 GB of additional RAM committed for the backplane. Unraid hosts with 16 GB+ should have no issue.

### Exemplars (a chart point to its trace)

In Grafana, the latency panel shows points on its p99 query. Select one to open the trace of that request. Only sampled requests leave a point, so with the default 10% sampling there are few on a quiet system. Three settings make this work: `enable_open_metrics` in the collector config, `--enable-feature=exemplar-storage` on Prometheus, and `exemplar` on the panel query.

Exemplar storage is an experimental Prometheus feature flag, turned on here for the example. It is a fixed-size buffer in memory, by default 100,000 exemplars. Prometheus documents about 100 bytes for one that holds only a trace id; these also hold a span id, so expect somewhat over 10 MB when the buffer is full. `storage.exemplars.max_exemplars` in `prometheus.yml` changes the size.

### High-cardinality watchout

Atlas's OTel SDK should NOT attach `tenant_id` as an unbounded label on traces or metrics. Per-tenant labels work for low-tenant-count homelabs but explode for multi-tenant SaaS. Use `tenant_id` as a span attribute (high cardinality is fine in trace storage) but NOT as a Prometheus metric label.

### Trace sampling

atlas keeps 10% of traces by default. To change that, set `OTEL_TRACES_SAMPLER` and `OTEL_TRACES_SAMPLER_ARG`; see [`docs/operator/observability-tuning.md`](../../docs/operator/observability-tuning.md).

## Phase B + C — done (slice 121)

Slice 121 wired the atlas OTel SDK end-to-end. With this bundle deployed and [atlas connected](#connect-atlas-to-the-collector), traces reach Tempo and metrics reach Prometheus. `dashboards/security-atlas-overview.json` and the trace-to-metrics links in `grafana-datasources.yaml` query the names atlas exports, and `internal/api/observability_names_test.go` fails when they differ. A few things to expect:

- HTTP metrics keep the labels the dashboard uses, for fewer series: method and status code, and on the request duration also `http_route`, the router's pattern (`/v1/anchors/{id}`, never the requested path). A request that matches no route has no `http_route`, so the two by-route panels group those requests under an empty route. The OTel SDK keeps at most 2000 label combinations per metric; past that, new ones are folded into one `otel_metric_overflow="true"` series with no method, status code or route. `OTEL_GO_X_CARDINALITY_LIMIT` in atlas's environment changes the cap (the compose files in `deploy/docker/` do not pass it through).
- The 5xx and slow-trace panels are empty until something fails or takes over 500ms. Traces are also sampled, at 10% by default.
- atlas does not write trace ids to its logs, so the trace-to-logs link shows atlas's lines around the span's time.

What's wired on the atlas side:

- `cmd/atlas/main.go` initializes the OTel SDK BEFORE the pgx pool comes up. When `OTEL_EXPORTER_OTLP_ENDPOINT` is unset, init is a NO-OP — atlas serves traffic with zero telemetry overhead.
- HTTP server: `otelhttp.NewHandler(routeLabel(router), "atlas-http")` at the outermost middleware layer, `routeLabel` adding the route pattern; `/health`, `/metrics`, `/v1/version`, `/v1/install-state` excluded from spans (high-frequency probes).
- DB pool: every `pgxpool.New` call goes through `atlasotel.NewTracedPool`, which attaches the `otelpgx` tracer. Every SQL query becomes a child span under the request span; `db.statement` carries the parameterized form (`$N` placeholders, never inline values).
- NATS: producer-side span on each `Publish`, W3C `traceparent` header injected into the message; consumer extracts it and starts a linked child span. Evidence ingest becomes one trace from HTTP push → publisher span → consumer span → DB write.
- Go runtime metrics (`go_goroutine_count`, `go_memory_used_bytes`, etc. in Prometheus) auto-emitted at 15s cadence.
- Opt-in `/metrics` Prometheus scrape endpoint via `ATLAS_METRICS_FALLBACK_ENABLE=true`. OFF by default — when on, operators MUST gate at the network layer (it's an unauthenticated read surface).
