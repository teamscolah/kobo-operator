# kobo-operator

A Kubernetes operator for [KoboToolbox](https://www.kobotoolbox.org/). One `KoboToolbox` resource
describes an install: KPI, its Celery workers and beat, and Enketo. The operator derives every URL,
connection string and pod spec from it, migrates the database before rolling a new version, and
generates secrets once.

It builds on what [kobo-helm-chart](https://github.com/teamscolah/kobo-helm-chart) taught about
running Kobo on Kubernetes.

**Status:** early. The operator writes the configuration, migrates the databases with a Job before
a new KPI version or new database settings reach the pods, and runs the workloads (KPI with its
nginx sidecar, the Celery workers and beat, Enketo, optional Flower, Services, Ingress, HPAs and
PDBs). `kubectl get kobo` shows the phase: Pending, Migrating, Upgrading, Ready, Degraded or Failed.
It has not yet been run against real databases (P5 in the plan).

A failed migration leaves the running version alone. Read the Job's logs
(`kubectl logs job/<name>-migrate-<hash>`), fix the cause, then delete the Job and the operator
runs it again.

## Moving from kobo-helm-chart

`kobo-operator import` reads a release of kobo-helm-chart 8.x and prints an equivalent
`KoboToolbox`. First it copies what `helm uninstall` would delete, into new Secrets that Helm does
not own:

| Secret | Holds |
|---|---|
| `<name>-keys` | `DJANGO_SECRET_KEY` and the Enketo API key, so sessions, API tokens and Enketo links keep working |
| `<name>-postgres`, `<name>-mongo`, `<name>-redis` | the database URLs, read from the running release |
| `<name>-s3` | the S3 keys, when media are on S3 |
| `<name>-imported-kpi-env`, `<name>-imported-enketo-env` | every other variable the release sets, also as ConfigMaps, loaded by the matching pods |

Secret values are never printed. The command refuses a release that would lose data or stop working
once moved: one running the chart's own PostgreSQL, MongoDB or Redis, more than one Redis server,
Enketo off Redis database 0, KPI and KoboCAT media in different buckets, or a public URL it cannot
work out. Settings with no `KoboToolbox` field are listed as warnings. Running it again is safe: an
existing Secret with the same data is left alone, and one with different data stops the import.

1. Import, and read the warnings and to-dos it prints:

   ```sh
   make build
   bin/manager import --release kobo -n kobo > kobo.yaml
   ```

   `--name` sets the `KoboToolbox`'s name (default: the release's), `--dry-run` creates nothing,
   and `--kubeconfig` and `--context` choose the cluster.

2. Review `kobo.yaml`. Scaling, resources, scheduling, Ingress, trusted proxies and image pull
   secrets are carried over.

3. If the media are on a volume, create the claim the to-do names (`<name>-media`, ReadWriteMany)
   and copy the files into it: KPI's media into `kpi/` and KoboCAT's into `kobocat/`. The operator
   uses an existing claim as is. Media on S3 stay where they are.

4. Remove the chart, keeping its history so you can roll back. This deletes its workloads, Ingresses
   and Secrets, but not your databases or volumes:

   ```sh
   helm uninstall kobo -n kobo --keep-history
   ```

5. Apply the `KoboToolbox`. The operator runs the migration Job, which changes nothing at the same
   KPI version, then starts the pods:

   ```sh
   kubectl apply --server-side -f kobo.yaml
   kubectl get kobo -n kobo -w
   ```

To go back to the chart, delete the `KoboToolbox` (the keys Secret and the media claim stay) and roll
the release back to its last revision, as `helm history` lists it. The revision number is required
after an uninstall:

```sh
kubectl delete kobotoolbox kobo -n kobo
helm history kobo -n kobo
helm rollback kobo <revision> -n kobo
```

Roll back before moving to a newer KPI version with the operator. After that, the databases are
migrated past the version the release runs.

## Development

Requires Go (see `go.mod`), Docker, and access to a Kubernetes cluster. Built with
[Kubebuilder](https://book.kubebuilder.io/) v4.16.0.

```sh
make build        # manager binary
make test         # unit and envtest suites
make lint         # golangci-lint
make test-e2e     # end-to-end tests on a dedicated minikube profile
make docker-build # image ghcr.io/teamscolah/kobo-operator:$(cat VERSION)
```

## Local cluster

`make setup-test-e2e` starts a minikube profile named `kobo-operator-test-e2e` with its own
kubeconfig in `bin/e2e-kubeconfig`, so your `~/.kube/config` context is left alone.

```sh
make setup-test-e2e
export KUBECONFIG=$PWD/bin/e2e-kubeconfig
make docker-build
minikube -p kobo-operator-test-e2e image load ghcr.io/teamscolah/kobo-operator:$(cat VERSION)
make install deploy
make cleanup-test-e2e   # delete the profile
```

The CRD is about 800 KB, over the 256 KB limit of client-side `kubectl apply`, so `make install`
and `make deploy` use `kubectl apply --server-side`. Do the same with any manifest you apply by hand.

## Versioning

`VERSION` is the single source for the release version and image tag. It changes when a release is
cut, not with each change: until then, changes go under the current version's entry in
`CHANGELOG.md`. CI fails a pull request if `VERSION` names a release that is already tagged, or has
no `# <version>` entry in the changelog.

## License

[AGPL-3.0](LICENSE), the same as kobo-helm-chart, from which parts of the nginx and uWSGI
configuration are derived.
