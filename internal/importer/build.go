package importer

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

const (
	labelCreatedBy = "app.kubernetes.io/created-by"
	labelInstance  = "app.kubernetes.io/instance"
	importerName   = "kobo-operator-import"

	keyURL = "url"

	envDatabaseURL   = "DATABASE_URL"
	envBrokerURL     = "CELERY_BROKER_URL"
	envCacheURL      = "CACHE_URL"
	envSessionURL    = "REDIS_SESSION_URL"
	envKCDatabaseURL = "KC_DATABASE_URL"
	envEnketoRedis   = "ENKETO_REDIS_MAIN_URL"
)

// Live is what the import reads from the cluster besides the release itself.
type Live struct {
	KPISecret    map[string]string
	EnketoSecret map[string]string
	// MediaClaim is the claim mounted through kpi.extraVolumes, if any.
	MediaClaim *corev1.PersistentVolumeClaim
}

// Plan is everything an import creates. Nothing in it has an owner, so deleting the
// KoboToolbox later leaves the copied secrets in place.
type Plan struct {
	KoboToolbox *kobov1alpha1.KoboToolbox
	Secrets     []*corev1.Secret
	ConfigMaps  []*corev1.ConfigMap
	// Warnings are settings that do not carry over; Steps are what the user must do by hand.
	Warnings []string
	Steps    []string
}

type builder struct {
	name, namespace string
	rel             *Release
	v               *chartValues
	live            Live
	plan            *Plan
	kt              *kobov1alpha1.KoboToolbox
}

// Build maps a release onto a KoboToolbox named name. It refuses anything it cannot carry over
// without losing data or breaking the install.
func Build(name, namespace string, rel *Release, live Live) (*Plan, error) {
	v, err := parseValues(rel.Values)
	if err != nil {
		return nil, err
	}
	b := &builder{name: name, namespace: namespace, rel: rel, v: v, live: live, plan: &Plan{}}
	b.kt = &kobov1alpha1.KoboToolbox{
		TypeMeta:   metav1.TypeMeta{APIVersion: kobov1alpha1.GroupVersion.String(), Kind: "KoboToolbox"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	}
	b.plan.KoboToolbox = b.kt

	for _, step := range []func() error{
		b.checkDatabasesExternal,
		b.versions,
		b.hosts,
		b.keys,
		b.databases,
		b.storage,
		b.networking,
		b.components,
		b.extraEnv,
	} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	b.warnUnsupported()
	b.kt.Spec.ImagePullSecrets = v.ImagePullSecrets
	return b.plan, nil
}

func (b *builder) checkDatabasesExternal() error {
	var bundled []string
	for name, on := range map[string]bool{
		"postgresql": b.v.Postgresql.Enabled, "mongodb": b.v.Mongodb.Enabled, "redis": b.v.Redis.Enabled,
	} {
		if on {
			bundled = append(bundled, name)
		}
	}
	if len(bundled) == 0 {
		return nil
	}
	slices.Sort(bundled)
	return fmt.Errorf("the release runs the chart's own %s; helm uninstall would delete it. "+
		"Move the data to databases you run, point the release at them with a helm upgrade, then import",
		strings.Join(bundled, ", "))
}

func (b *builder) versions() error {
	if b.v.KPI.Version == "" || b.v.Enketo.Version == "" {
		return fmt.Errorf("the release sets no kpi.version or enketo.version")
	}
	b.kt.Spec.Version = kobov1alpha1.VersionSpec{KPI: b.v.KPI.Version, Enketo: b.v.Enketo.Version}
	return nil
}

// hosts follows KPI's own fallbacks: an explicit URL, else the chart's guess from the first
// ingress host, else <subdomain>.PUBLIC_DOMAIN_NAME.
func (b *builder) hosts() error {
	env := stringMap(b.v.KPI.Env.Normal)
	scheme := env["PUBLIC_REQUEST_SCHEME"]
	if scheme == "" {
		scheme = "https"
	}
	resolve := func(field, urlKey string, ing ingressValues, subKey string) (kobov1alpha1.PublicURL, error) {
		raw := env[urlKey]
		if raw == "" && ing.Enabled && len(ing.Hosts) > 0 {
			raw = "https://" + ing.Hosts[0].Host
		}
		if raw == "" && env[subKey] != "" && env["PUBLIC_DOMAIN_NAME"] != "" {
			raw = scheme + "://" + env[subKey] + "." + env["PUBLIC_DOMAIN_NAME"]
		}
		u, err := url.Parse(raw)
		if raw == "" || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return "", fmt.Errorf("cannot tell the public %s URL: set kpi.env.normal.%s in the release, "+
				"or add it to the printed KoboToolbox", field, urlKey)
		}
		return kobov1alpha1.PublicURL(u.Scheme + "://" + u.Host), nil
	}
	var err error
	h := &b.kt.Spec.Hosts
	if h.KPI, err = resolve("KPI", "KOBOFORM_URL", b.v.KPI.Ingress, "KOBOFORM_PUBLIC_SUBDOMAIN"); err != nil {
		return err
	}
	if h.Kobocat, err = resolve("KoboCAT", "KOBOCAT_URL", b.v.Kobocat.Ingress, "KOBOCAT_PUBLIC_SUBDOMAIN"); err != nil {
		return err
	}
	h.Enketo, err = resolve("Enketo", "ENKETO_URL", b.v.Enketo.Ingress, "ENKETO_EXPRESS_PUBLIC_SUBDOMAIN")
	return err
}

// keys copies the two values that would log every user out, or break Enketo, if regenerated.
// The operator adopts an existing <name>-keys Secret.
func (b *builder) keys() error {
	kpi, enk := b.live.KPISecret, b.live.EnketoSecret
	django, apiKey := kpi["DJANGO_SECRET_KEY"], kpi["ENKETO_API_KEY"]
	if django == "" || apiKey == "" {
		return fmt.Errorf("the KPI Secret has no DJANGO_SECRET_KEY or ENKETO_API_KEY")
	}
	if e := enk["ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY"]; e != "" && e != apiKey {
		return fmt.Errorf("the KPI and Enketo Secrets hold different Enketo API keys; make them match before importing")
	}
	b.addSecret(b.name+"-keys", map[string]string{"DJANGO_SECRET_KEY": django, "ENKETO_API_KEY": apiKey})
	return nil
}

func (b *builder) databases() error {
	kpi := b.live.KPISecret
	for _, k := range []string{envDatabaseURL, envKCDatabaseURL, "MONGO_DB_URL"} {
		if kpi[k] == "" {
			return fmt.Errorf("the KPI Secret has no %s", k)
		}
		if strings.Contains(kpi[k], "$(") {
			return fmt.Errorf("%s still holds a $(...) reference: it was built from the chart's own database", k)
		}
	}
	for _, k := range []string{envDatabaseURL, envKCDatabaseURL} {
		if _, err := kobo.NormalizePostgresURL(kpi[k]); err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
	}
	if err := kobo.ValidateMongoURL(kpi["MONGO_DB_URL"]); err != nil {
		return err
	}
	redis, err := b.redisBase()
	if err != nil {
		return err
	}

	pg := b.name + "-postgres"
	b.addSecret(pg, map[string]string{envDatabaseURL: kpi[envDatabaseURL], envKCDatabaseURL: kpi[envKCDatabaseURL]})
	mongo := b.name + "-mongo"
	b.addSecret(mongo, map[string]string{keyURL: kpi["MONGO_DB_URL"]})
	rd := b.name + "-redis"
	b.addSecret(rd, map[string]string{keyURL: redis})
	b.kt.Spec.Databases = kobov1alpha1.DatabasesSpec{
		Postgres: kobov1alpha1.PostgresSpec{URLSecretRef: &kobov1alpha1.LocalSecretRef{Name: pg}},
		Mongo:    kobov1alpha1.URLSource{URLSecretRef: kobov1alpha1.SecretKeyRef{Name: mongo, Key: keyURL}},
		Redis:    kobov1alpha1.URLSource{URLSecretRef: kobov1alpha1.SecretKeyRef{Name: rd, Key: keyURL}},
	}
	return nil
}

// redisBase finds the one Redis server every URL points at. The operator assigns the database
// numbers; Enketo's must stay 0 or Enketo loses its form links.
func (b *builder) redisBase() (string, error) {
	urls := map[string]string{}
	for _, k := range []string{envBrokerURL, envSessionURL, envCacheURL, envEnketoRedis} {
		if v := b.live.KPISecret[k]; v != "" {
			urls[k] = v
		}
	}
	for _, k := range []string{envEnketoRedis, "ENKETO_REDIS_CACHE_URL"} {
		if v := b.live.EnketoSecret[k]; v != "" {
			urls["Enketo "+k] = v
		}
	}
	if urls[envBrokerURL] == "" {
		return "", fmt.Errorf("the KPI Secret has no CELERY_BROKER_URL")
	}
	base, err := redisServer(urls[envBrokerURL])
	if err != nil {
		return "", fmt.Errorf("CELERY_BROKER_URL: %w", err)
	}
	for _, k := range slices.Sorted(maps.Keys(urls)) {
		other, err := redisServer(urls[k])
		if err != nil {
			return "", fmt.Errorf("%s: %w", k, err)
		}
		if other != base {
			return "", fmt.Errorf("%s points at a different Redis server than CELERY_BROKER_URL; the operator uses one", k)
		}
		db := redisDB(urls[k])
		want, ok := redisDBs[k]
		switch {
		case !ok || db == want.db:
		case want.db == kobo.RedisDBEnketo:
			return "", fmt.Errorf("%s uses Redis database %d; Enketo's data is in database 0, which the operator always uses", k, db)
		default:
			b.warn(fmt.Sprintf("%s uses Redis database %d and the operator uses %d: %s", k, db, want.db, want.lost))
		}
	}
	if _, err := kobo.RedisURL(base, 0); err != nil {
		return "", err
	}
	return base, nil
}

// redisServer drops the database number, keeping credentials and parameters.
func redisServer(raw string) (string, error) {
	if strings.Contains(raw, "$(") {
		return "", fmt.Errorf("it still holds a $(...) reference: it was built from the chart's own Redis")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("not a Redis URL")
	}
	u.Path, u.RawPath = "", ""
	return u.String(), nil
}

func redisDB(raw string) int {
	u, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.Trim(u.Path, "/"))
	if err != nil {
		return 0
	}
	return n
}

// redisDBs are the numbers the operator assigns, and what starts empty if the release used
// another.
var redisDBs = map[string]struct {
	db   int
	lost string
}{
	envBrokerURL:               {kobo.RedisDBBroker, "queued tasks are left behind, so drain the Celery queues before switching"},
	envSessionURL:              {kobo.RedisDBSession, "sessions start empty, so everyone signs in again"},
	envCacheURL:                {kobo.RedisDBCache, "the cache starts empty"},
	envEnketoRedis:             {kobo.RedisDBEnketo, ""},
	"Enketo " + envEnketoRedis: {kobo.RedisDBEnketo, ""},
}

var storageKeys = []string{
	"DEFAULT_FILE_STORAGE", "KPI_DEFAULT_FILE_STORAGE", "KOBOCAT_DEFAULT_FILE_STORAGE",
	"AWS_STORAGE_BUCKET_NAME", "KPI_AWS_STORAGE_BUCKET_NAME", "KOBOCAT_AWS_STORAGE_BUCKET_NAME",
	"AWS_S3_REGION_NAME", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
}

func (b *builder) storage() error {
	env := stringMap(b.v.KPI.Env.Normal)
	maps.Copy(env, b.live.KPISecret)
	first := func(keys ...string) string {
		for _, k := range keys {
			if env[k] != "" {
				return env[k]
			}
		}
		return ""
	}
	backend := first("DEFAULT_FILE_STORAGE", "KPI_DEFAULT_FILE_STORAGE")
	switch {
	case strings.HasSuffix(backend, "S3Boto3Storage"):
		return b.s3(first("AWS_STORAGE_BUCKET_NAME", "KPI_AWS_STORAGE_BUCKET_NAME"), env)
	case backend != "":
		return fmt.Errorf("media use the %s backend; the operator supports S3 or a shared volume", backend)
	}
	return b.filesystem()
}

func (b *builder) s3(bucket string, env map[string]string) error {
	if bucket == "" {
		return fmt.Errorf("media are on S3 but no AWS_STORAGE_BUCKET_NAME is set")
	}
	if kc := env["KOBOCAT_AWS_STORAGE_BUCKET_NAME"]; kc != "" && kc != bucket {
		return fmt.Errorf("KPI media are in bucket %q and KoboCAT media in %q; the operator uses one bucket for both. "+
			"Copy them into one bucket first", bucket, kc)
	}
	s3 := &kobov1alpha1.S3Storage{Bucket: bucket, Region: env["AWS_S3_REGION_NAME"]}
	if id, key := env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"]; id != "" || key != "" {
		name := b.name + "-s3"
		b.addSecret(name, map[string]string{"AWS_ACCESS_KEY_ID": id, "AWS_SECRET_ACCESS_KEY": key})
		s3.CredentialsSecretRef = &kobov1alpha1.LocalSecretRef{Name: name}
	}
	b.kt.Spec.Storage.S3 = s3
	return nil
}

func (b *builder) filesystem() error {
	media := kobo.MediaClaimName(b.kt)
	fs := &kobov1alpha1.FilesystemStorage{Size: resource.MustParse("100Gi")}
	b.kt.Spec.Storage.Filesystem = fs
	c := b.live.MediaClaim
	if c == nil {
		b.warn("the release keeps media inside the pods, with no volume, so there are no files to copy. " +
			"Set storage.filesystem.size to what you need (100Gi is a placeholder)")
		return nil
	}
	if size, ok := c.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		fs.Size = size
	}
	fs.StorageClassName = c.Spec.StorageClassName
	if c.Name == media {
		b.step(fmt.Sprintf("The operator will use the existing claim %s as is. Move its files into a kpi/ folder "+
			"(KPI media) and a kobocat/ folder (KoboCAT media) before applying the KoboToolbox", media))
		return nil
	}
	b.step(fmt.Sprintf("Before applying the KoboToolbox, create a ReadWriteMany claim %s of at least %s and copy the "+
		"media from %s into it: KPI media into kpi/ and KoboCAT media into kobocat/. The operator uses an existing "+
		"claim as is", media, fs.Size.String(), c.Name))
	return nil
}

func (b *builder) addSecret(name string, data map[string]string) {
	b.plan.Secrets = append(b.plan.Secrets, &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: b.meta(name),
		Type:       corev1.SecretTypeOpaque,
		Data:       toBytes(data),
	})
}

func toBytes(m map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

func (b *builder) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: name, Namespace: b.namespace,
		Labels: map[string]string{labelCreatedBy: importerName, labelInstance: b.name},
	}
}

func (b *builder) warn(s string) { b.plan.Warnings = append(b.plan.Warnings, s) }
func (b *builder) step(s string) { b.plan.Steps = append(b.plan.Steps, s) }
