# kobo-operator

A Kubernetes operator for [KoboToolbox](https://www.kobotoolbox.org/). One `KoboToolbox` resource
describes an install: KPI, its Celery workers and beat, and Enketo. The operator derives every URL,
connection string and pod spec from it, migrates the database before rolling a new version, and
generates secrets once.

It builds on what [kobo-helm-chart](https://github.com/teamscolah/kobo-helm-chart) taught about
running Kobo on Kubernetes. The design, and the lessons it takes from the chart, are in
[docs/plan.md](docs/plan.md).

**Status:** early. The API validates a `KoboToolbox` and the operator writes its configuration; workloads come next (P2 in the plan).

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

## Versioning

`VERSION` is the single source for the release version and image tag. It changes when a release is
cut, not with each change: until then, changes go under the current version's entry in
`CHANGELOG.md`. CI fails a pull request if `VERSION` names a release that is already tagged, or has
no `# <version>` entry in the changelog.

## License

[AGPL-3.0](LICENSE), the same as kobo-helm-chart, from which parts of the nginx and uWSGI
configuration are derived.
