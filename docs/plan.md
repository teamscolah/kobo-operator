# kobo-operator: plan

A Kubernetes operator that runs KoboToolbox (KPI, its Celery workers and beat, and Enketo) from a
single `KoboToolbox` custom resource. It replaces the parts of
[kobo-helm-chart](https://github.com/teamscolah/kobo-helm-chart) that a template engine handles
badly: ordering upgrades, minting and rotating secrets, and keeping a dozen pod specs consistent.

Status: P0, P1 and P2 done.

## Goals

- One custom resource describes a Kobo install. The operator derives every URL, connection string
  and pod spec from it.
- Upgrades happen in order: migrate the database for the target version, then roll the workloads.
  A failed migration leaves the old version running and says why in `status`.
- Secrets are generated once, never re-generated, and changing one restarts the pods that read it.
- Anyone running the Helm chart can move to the operator without losing data or secrets.

## Non-goals (v1)

- Running PostgreSQL, MongoDB or Redis. The chart's bundled databases are "testing only", rely on
  Bitnami images that are now `bitnamilegacy`, and are behind the two hardest upgrade notes in its changelog
  (the Valkey 7.0.0 volume rename and the MongoDB 6.0.0 downtime). The operator connects to databases you provide. For
  development, `config/samples/dev-databases/` will ship plain manifests.
- Backups and restores of those databases.
- The `kpi-metrics` deployment. It pulls a private ECR image and only works for KoboToolbox's own
  instances.
- A web UI or a multi-tenant control plane.

## Lessons from the Helm chart

Each one is a bug fixed in the chart's history, an upgrade note, or a defect still in the templates.
The right-hand column is what the operator does about it.

| # | What happened in the chart | Operator design |
|---|---|---|
| 1 | Secrets live in plain values with `change_me_please` defaults. | Generate `DJANGO_SECRET_KEY` and the Enketo API key on first reconcile and store them in an owned Secret. Never generate them again. A user-supplied Secret takes precedence. |
| 2 | With `existingSecret`, pods do not restart when the Secret changes ("run kubectl rollout restart", 7.3.0). | Watch every referenced Secret and stamp a hash of the keys each pod reads into its template. Change a value and the pods that read it roll. |
| 3 | Switching to `existingSecret` with the generated Secret's name makes the next upgrade delete it while pods still use it. | Generated and user-supplied Secrets never share names. The operator never deletes a Secret it did not create. |
| 4 | Postgres URLs are inconsistent: the docs require `postgis://` for KoboCAT, but the migration and post-install Jobs build `KC_DATABASE_URL` with `postgres://`. | One connection-string builder, used by every pod, with unit tests for each scheme. |
| 5 | Passwords are spliced into URLs as `$(POSTGRES_PASSWORD)` without encoding, so a `@` or `/` in a password breaks the URL. | Build URLs from host, user, database and password parts and percent-encode them. A full URL in a Secret is still accepted as-is. |
| 6 | The public KPI URL is guessed from the first ingress host, with `https` assumed. | `spec.hosts` names the KPI, KoboCAT and Enketo URLs explicitly. Ingress, nginx domain routing and the `KOBOFORM_URL`, `KOBOCAT_URL` and `ENKETO_URL` variables all come from there. |
| 7 | Redis database numbers (0 Enketo, 1 session, 2 KPI broker, 4 cache) are a convention in a values comment. The chart also sets `SERVICE_ACCOUNT_BACKEND_URL` on 6, which current KPI no longer reads. | Take one Redis endpoint and assign the numbers in code, with a test that pins them. A base URL that already names a database is rejected. |
| 8 | The beat Deployment uses the default `RollingUpdate` strategy, so a rollout briefly runs two schedulers and fires scheduled tasks twice. | Beat uses `Recreate` and is always one replica. |
| 9 | The beat scheduler class changed at KPI 2.026.07g; older versions must override it by hand. | Defaults that depend on the KPI version are chosen from the version, in a table with a test per row. |
| 10 | Migrations run as a Helm `pre-upgrade` hook with a 600 s deadline. A slow migration fails the release, and `hook-succeeded` deletes the Job and its logs. | A migration Job per target version and config hash. Workloads roll only after it succeeds. The last Job is kept for its logs, its outcome is a status condition, and there is no deadline unless you set one. |
| 11 | Every KPI-image pod repeats its env block. Fixes had to be copied to each one: the post-install Job had no env until 7.0.1, and `imagePullSecrets` was missing from some pods until 7.0.2. Beat even uses the workers' affinity. | One builder for the KPI environment and one for the pod template. Web, workers, beat and Jobs differ only in command, resources and scheduling. Each component has its own scheduling fields. |
| 12 | The nginx sidecar config was most of the chart's recent work: an unprivileged port, protected media, KoboCAT-to-KPI domain routing, an OpenRosa 404 on the KPI host, trusted proxy CIDRs and `X-Forwarded-Proto`. | Port `nginx.conf` as a Go template with golden-file tests for each case. Keep every option that has a real use. |
| 13 | The S3 `protected-s3` location hard-codes `resolver 8.8.8.8`, which fails on clusters without egress to Google DNS. | Use the pod's resolver from `/etc/resolv.conf`, with an override. |
| 14 | The Enketo CSP default changed in three releases in a row (8.1.0 to 8.1.2). | Defaults are versioned with the operator and documented in the changelog. `extraEnv` overrides any of them. |
| 15 | MongoDB failover is not retried by KPI, so a replica-set election causes brief errors. | Document it. Readiness checks only KPI's own health endpoint: tying it to the databases would mark every pod unready during a short failover and turn brief errors into a full outage. |
| 16 | The chart tries to stay "agnostic about the environment variables set for each service". | Keep that. The operator sets what it derives, and per-component `extraEnv` and `envFrom` let users set anything else. |
| 17 | PR CI checks that the version is new and that the changelog has an entry. | Same checks, with a single `VERSION` file as the source for the image tag, the install manifests and the release. `VERSION` moves when a release is cut, not on every change. |

### Lessons from scolah-operator

Mistakes we already made on another operator, which cost real time:

- **Exec probes default to a 1 s timeout.** Set `timeoutSeconds` on every probe. The Celery
  `inspect ping` probe in particular needs about 30 s.
- **No memory limit means OOM kills that look like application crashes.** Every container gets
  requests and limits by default.
- **Kubernetes injects `<SERVICE>_PORT=tcp://...` for each Service.** A Service named `kpi` or
  `redis` would collide with app settings. Set `enableServiceLinks: false` on every pod.
- **`optional: true` omits a variable, while compose defines it empty.** The env builder always
  defines declared variables.
- **Teardown must not depend on validation.** An install with an invalid spec must still be
  deletable. Track what was applied in `status` and tear down from that.
- **Leader-election RBAC belongs to the manager.** Declare it explicitly and pin it with a test, or
  a regenerated role silently starts no controllers.
- **Deleting the custom resource must not delete data.** Owner references cover the workloads;
  PVCs for filesystem media are retained unless `spec.deletionPolicy: Delete`.
- **Kobo images are amd64-only.** Default node affinity to `kubernetes.io/arch: amd64`, and run e2e
  on an amd64 runner. The operator image itself is multi-arch.

## API: `kobo.scolah.com/v1alpha1`, kind `KoboToolbox` (namespaced)

```yaml
apiVersion: kobo.scolah.com/v1alpha1
kind: KoboToolbox
metadata:
  name: kobo
spec:
  version:
    kpi: "<kpi tag>"
    enketo: "<enketo tag>"
  hosts:
    kpi: https://kf.example.org
    kobocat: https://kc.example.org
    enketo: https://ee.example.org
  databases:
    postgres:            # KPI database and KoboCAT (postgis) database
      host: pg.example.internal
      kpiDatabase: koboform     # default
      kobocatDatabase: kobocat  # default
      credentialsSecretRef: { name: kobo-postgres }   # keys: username, password
      # or urlSecretRef: { name: kobo-pg-urls }       # keys: DATABASE_URL, KC_DATABASE_URL
    mongo:
      urlSecretRef: { name: kobo-mongo, key: url }
    redis:
      urlSecretRef: { name: kobo-redis, key: url }    # operator appends db numbers
  secretsRef: {}         # optional; otherwise generated once into <name>-keys, which has no owner
                         # and so survives deleting the KoboToolbox
  storage:
    s3: { bucket: kobo-media, credentialsSecretRef: { name: kobo-s3 } }
    # or filesystem: { storageClassName: ..., size: 100Gi }
    # Always ReadWriteMany: KPI and the workers are separate pods, so ReadWriteOnce fails
    # as soon as two of them land on different nodes.
  networking:
    ingress: { className: nginx, tlsSecretName: kobo-tls }
    trustedProxyCIDRs: []
    openRosaOnKobocatOnly: true
  components:            # every component: replicas, resources, autoscaling, pdb, scheduling, extraEnv
    kpi: {}
    enketo: {}
    workers:
      main: {}
      lowPriority: {}
      kobocat: {}
      longRunning: {}
    beat: {}
    flower: { enabled: false }
  imagePullSecrets: []
status:
  phase: Ready           # Pending | Migrating | Upgrading | Ready | Degraded | Failed
  observedGeneration: 3
  currentVersion: { kpi: "<kpi tag>", enketo: "<enketo tag>" }
  conditions: [ ConfigValid, DatabasesReachable, SecretsReady, Migrated, Available ]
```

`spec.version` is required, as in the chart, so nothing upgrades without someone choosing to.
Gateway API `HTTPRoute` can replace Ingress in a later version if a user needs it.

## Reconcile order

1. Validate the spec. Set `ConfigValid` and stop if it fails, except for deletion, which never
   waits on validation.
2. Generate missing secrets. Resolve every referenced Secret and compute the env hash.
3. Render ConfigMaps (KPI env, Enketo env, `nginx.conf`, `run-uwsgi.sh`).
4. Check that Postgres, Mongo and Redis are reachable from a short-lived pod or the manager.
   Set `DatabasesReachable`.
5. If the target KPI version or the migration-relevant config differs from the last successful
   migration, run the migration Job and wait for it. A failure sets `Migrated=False` and keeps the
   old workloads. A migration running longer than `spec.migration.warnAfter` (default 30 min)
   sets `MigrationSlow=True`, so a stuck one is visible without a deadline killing a slow one.
6. Apply the workloads: KPI web with its nginx sidecar, the four worker pools, beat, Enketo and
   Flower, plus Services, Ingress, HPAs and PDBs. Prune objects that a later spec no longer needs.
7. Report availability from Deployment status.

## Moving from the Helm chart

A `kobo-operator import` command reads a chart release's values and live Secrets and writes an
equivalent `KoboToolbox`. It copies the chart's generated Secret values into Secrets the operator
owns, because `helm uninstall` deletes the originals, so sessions and API keys survive. You then
scale the release down and uninstall it. We test this against the chart's latest major version.

## Build

- Go, controller-runtime and the Kubebuilder v4.16.0 layout, the same stack as scolah-operator.
- Tests:
  - Unit tests for the URL, env and nginx builders, with golden files.
  - envtest for the reconciler.
  - e2e in minikube on an amd64 GitHub runner, with the dev database manifests, covering install, an
    upgrade between two KPI versions, a failed migration, and Secret rotation.
- Releases: multi-arch operator image on GHCR, `install.yaml`, and a small Helm chart for the
  operator itself, all versioned from `VERSION`.
- License: AGPL-3.0, the same as the chart. The nginx config and the uWSGI script are derived from
  it.

## P1 as built

- `KoboToolbox` v1alpha1 with CEL validation: required versions; http(s) URLs with a host and no
  path or query; exactly one of `s3` and `filesystem`; exactly one of Postgres `host` and
  `urlSecretRef`, with credentials required alongside `host`. `networking` and `components` arrive
  with the workloads in P2.
- `internal/kobo`: one builder for every connection string and for the KPI and Enketo
  environments, plus the version-gated beat scheduler. The Enketo defaults are the chart's 8.1.2
  values; its embedded logo is left out.
- The reconciler writes `<name>-keys` (generated once, no owner, adopted if it already exists),
  and owned `<name>-kpi-env` and `<name>-enketo-env` Secrets and ConfigMaps. It refuses to
  overwrite an object of those names that it does not control (`NameConflict`), and reports
  `ConfigValid` (`MissingSecret`, `InvalidConfig`) and `SecretsReady`. A change to any referenced
  Secret triggers a reconcile.
- Not done yet: the env hash is computed in P2, once there are pods to stamp it on.

## P2 as built

- `spec.components` (kpi, enketo, workers main/lowPriority/kobocat/longRunning, beat, flower):
  replicas or autoscaling (not both), a PDB, resources, node selector, affinity, tolerations,
  `extraEnv` (replaces an operator variable by name) and `envFrom`. Beat has no scaling fields.
  `spec.networking`: Ingress (class, one TLS Secret for all hosts, annotations), trusted proxy
  CIDRs, `openRosaOnKobocatOnly` (default true). `spec.imagePullSecrets`.
- One container builder for every KPI-image pod and one pod builder for all pods: no service
  links, no service account token, amd64 affinity unless overridden, the chart's resources as
  defaults, `fsGroup` 1000. Every probe has a timeout; the Celery ping probe has 30 s.
- Pod templates carry `kobo.scolah.com/config-hash`. Workers, beat and Flower hash the KPI env;
  KPI web also hashes `nginx.conf` and `run-uwsgi.sh`; Enketo hashes its own env. A rotated
  Mongo password rolls KPI and the workers but not Enketo.
- nginx: the chart's template as Go `text/template`, golden files in `internal/kobo/testdata`,
  each checked with `nginx -t` in `nginx:1.31`. It listens on 8080. Domain routing turns on when
  the KPI and KoboCAT hosts differ. `/protected/` is served from the media claim with filesystem
  storage, and `/protected-s3/` otherwise. The resolver comes from the image's
  `NGINX_ENTRYPOINT_LOCAL_RESOLVERS`, with envsubst limited to that one variable.
- Filesystem media: claim `<name>-media` (ReadWriteMany, no owner, an existing claim is used
  as-is), subPaths `kpi` and `kobocat` at KPI's two media roots, KoboCAT's mounted read-only in nginx.
- Objects are written with create-or-update (as in P1) instead of server-side apply. Replicas are
  left alone while an HPA owns them. HPAs, PDBs, Flower and the Ingress are deleted when the spec
  drops them, and only if this KoboToolbox controls them. A Deployment of the same name that it
  does not control gives `Available=False`, `NameConflict`.
- The CRD is about 800 KB because each component embeds core schemas, so install and deploy use
  server-side apply.
- Dropped from the chart: `CELERY_WORKER_AUTOSCALE` and `CELERY_WORKER_MAX_TASKS_PER_CHILD`
  (neither KPI nor Celery reads them; KPI reads `CELERYD_MAX_TASKS_PER_CHILD`), `POD_IP`,
  `SERVER_ROLE`, the direct uWSGI Service port, and the nginx large-header and timeout options.
  `CELERYD_MAX_TASKS_PER_CHILD` can be set through `extraEnv`.
- Not verified until real pods run (P5): that kubelet-created media subPaths are writable by uid
  1000 on the target storage, and that Enketo accepts a Redis URL ending in `/0`. Workloads start
  before any migration has run; P3 adds the migration gate.

## Phases

| Phase | Delivers |
|---|---|
| P0 | Repo scaffold: Kubebuilder layout, CI (lint, test, version and changelog checks), license, README, this plan. |
| P1 | v1alpha1 API, validation, secret generation, URL/env builders, ConfigMaps. Unit tests. |
| P2 | Workloads, Services, Ingress, nginx sidecar, HPA, PDB, env-hash rollouts. envtest. |
| P3 | Migration Job and ordered upgrades, version-gated defaults, status conditions, deletion policy. |
| P4 | `import` from a Helm release and a migration guide. Chart users are the main audience. |
| P5 | minikube e2e on amd64, release pipeline, install manifests, operator Helm chart. |

## Decisions

1. Repo: `teamscolah/kobo-operator`, public.
2. API group: `kobo.scolah.com`. A neutral group such as `kobotoolbox.io` would suit upstreaming
   later, but we do not own that domain.
3. Databases are bring-your-own in v1 (above), and Ingress comes before Gateway API.
4. e2e runs on minikube (Kubernetes v1.37.0), with its own kubeconfig so it never changes the
   developer's current context.
