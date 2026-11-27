# 0.0.1
- Project scaffold (Kubebuilder v4.16.0); plan in [docs/plan.md](docs/plan.md).
- `KoboToolbox` v1alpha1 API with CEL validation (versions, public URLs, storage, Postgres).
- Generates `DJANGO_SECRET_KEY` and the Enketo API key once into `<name>-keys`, or reads them from `spec.secretsRef`.
- Writes the KPI and Enketo environments into owned `<name>-kpi-env` and `<name>-enketo-env` Secrets and ConfigMaps: percent-encoded `postgis://` URLs, Redis database numbers assigned by the operator.
- Status conditions `ConfigValid` and `SecretsReady`; a change to any referenced Secret triggers a reconcile.
- No workloads yet.
