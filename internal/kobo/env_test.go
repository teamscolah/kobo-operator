package kobo

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

const (
	testEnketoKey = "enketo-key"
	testEnketoDB0 = "redis://:r@redis:6379/0"
	testBucket    = "media"
)

func sampleKobo() *kobov1alpha1.KoboToolbox {
	return &kobov1alpha1.KoboToolbox{
		ObjectMeta: metav1.ObjectMeta{Name: "kobo", Namespace: "ns"},
		Spec: kobov1alpha1.KoboToolboxSpec{
			Version: kobov1alpha1.VersionSpec{KPI: "2.026.07g", Enketo: "7.5.1"},
			Hosts: kobov1alpha1.HostsSpec{
				KPI:     "https://kf.example.org/",
				Kobocat: "https://kc.example.org",
				Enketo:  "https://ee.example.org/",
			},
			Databases: kobov1alpha1.DatabasesSpec{
				Postgres: kobov1alpha1.PostgresSpec{
					Host: "pg.internal", Port: 5432, KPIDatabase: "koboform", KobocatDatabase: "kobocat",
					CredentialsSecretRef: &kobov1alpha1.LocalSecretRef{Name: "pg"},
				},
			},
			Storage: kobov1alpha1.StorageSpec{
				Filesystem: &kobov1alpha1.FilesystemStorage{Size: resource.MustParse("10Gi")},
			},
		},
	}
}

func sampleInputs() Inputs {
	return Inputs{
		PostgresUser:     "kobo",
		PostgresPassword: "p@ss",
		MongoURL:         "mongodb://u:p@mongo:27017/formhub",
		RedisURL:         "redis://:r@redis:6379",
		DjangoSecretKey:  "django-key",
		EnketoAPIKey:     testEnketoKey,
	}
}

func TestKPIEnvConfig(t *testing.T) {
	env, err := KPIEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"KOBOFORM_URL":             "https://kf.example.org",
		"KOBOCAT_URL":              "https://kc.example.org",
		"ENKETO_URL":               "https://ee.example.org",
		"KOBOFORM_INTERNAL_URL":    "http://kobo-kpi",
		"KOBOCAT_INTERNAL_URL":     "http://kobo-kpi",
		"ENKETO_INTERNAL_URL":      "http://kobo-enketo",
		"ENKETO_VERSION":           "Express",
		"PUBLIC_REQUEST_SCHEME":    "https",
		"PUBLIC_DOMAIN_NAME":       "example.org",
		"KOBOCAT_PUBLIC_SUBDOMAIN": "kc",
	}
	for k, v := range want {
		if env.Config[k] != v {
			t.Errorf("Config[%s] = %q, want %q", k, env.Config[k], v)
		}
	}
}

func TestKPIEnvSecret(t *testing.T) {
	env, err := KPIEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"DJANGO_SECRET_KEY":     "django-key",
		"ENKETO_API_KEY":        testEnketoKey,
		"ENKETO_API_TOKEN":      testEnketoKey,
		"DATABASE_URL":          "postgis://kobo:p%40ss@pg.internal:5432/koboform",
		"KC_DATABASE_URL":       "postgis://kobo:p%40ss@pg.internal:5432/kobocat",
		"MONGO_DB_URL":          "mongodb://u:p@mongo:27017/formhub",
		"ENKETO_REDIS_MAIN_URL": testEnketoDB0,
		"REDIS_SESSION_URL":     "redis://:r@redis:6379/1",
		"CELERY_BROKER_URL":     "redis://:r@redis:6379/2",
		"CACHE_URL":             "redis://:r@redis:6379/4",
	}
	for k, v := range want {
		if env.Secret[k] != v {
			t.Errorf("Secret[%s] = %q, want %q", k, env.Secret[k], v)
		}
	}
	for k := range env.Secret {
		if _, ok := env.Config[k]; ok {
			t.Errorf("%s is in both the Secret and the ConfigMap", k)
		}
	}
}

func TestKPIEnvFromPostgresURLs(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Databases.Postgres = kobov1alpha1.PostgresSpec{URLSecretRef: &kobov1alpha1.LocalSecretRef{Name: "pg-urls"}}
	in := sampleInputs()
	in.DatabaseURL = "postgres://a:b@pg/koboform"
	in.KobocatDatabaseURL = "postgresql://a:b@pg/kobocat?sslmode=require"

	env, err := KPIEnv(kt, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := env.Secret["DATABASE_URL"]; got != "postgis://a:b@pg/koboform" {
		t.Errorf("DATABASE_URL = %q", got)
	}
	if got := env.Secret["KC_DATABASE_URL"]; got != "postgis://a:b@pg/kobocat?sslmode=require" {
		t.Errorf("KC_DATABASE_URL = %q", got)
	}
}

func TestKPIEnvS3(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Storage = kobov1alpha1.StorageSpec{S3: &kobov1alpha1.S3Storage{
		Bucket: testBucket, Region: "eu-west-1",
		CredentialsSecretRef: &kobov1alpha1.LocalSecretRef{Name: "s3"},
	}}
	in := sampleInputs()
	in.AWSAccessKeyID = "AKIA"
	in.AWSSecretAccessKey = "shh"

	env, err := KPIEnv(kt, in)
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]string{
		"DEFAULT_FILE_STORAGE":            S3StorageBackend,
		"AWS_STORAGE_BUCKET_NAME":         testBucket,
		"KOBOCAT_DEFAULT_FILE_STORAGE":    S3StorageBackend,
		"KOBOCAT_AWS_STORAGE_BUCKET_NAME": testBucket,
		"AWS_S3_REGION_NAME":              "eu-west-1",
	}
	for k, v := range config {
		if env.Config[k] != v {
			t.Errorf("Config[%s] = %q, want %q", k, env.Config[k], v)
		}
	}
	if env.Secret["AWS_ACCESS_KEY_ID"] != "AKIA" || env.Secret["AWS_SECRET_ACCESS_KEY"] != "shh" {
		t.Errorf("S3 credentials missing from Secret: %v", env.Secret)
	}
}

func TestKPIEnvS3WithoutCredentialsSetsNoKeys(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Storage = kobov1alpha1.StorageSpec{S3: &kobov1alpha1.S3Storage{Bucket: testBucket}}

	env, err := KPIEnv(kt, sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Secret["AWS_ACCESS_KEY_ID"]; ok {
		t.Error("AWS_ACCESS_KEY_ID set without credentialsSecretRef; KPI would skip the pod identity")
	}
	if _, ok := env.Config["AWS_S3_REGION_NAME"]; ok {
		t.Error("AWS_S3_REGION_NAME set without a region")
	}
}

func TestKPIEnvFilesystemSetsNoStorageBackend(t *testing.T) {
	env, err := KPIEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"DEFAULT_FILE_STORAGE", "KOBOCAT_DEFAULT_FILE_STORAGE", "AWS_STORAGE_BUCKET_NAME"} {
		if _, ok := env.Config[k]; ok {
			t.Errorf("%s set for filesystem storage", k)
		}
	}
}

func TestKPIEnvRejectsBadRedis(t *testing.T) {
	in := sampleInputs()
	in.RedisURL = "redis://redis:6379/3"
	if _, err := KPIEnv(sampleKobo(), in); err == nil || !strings.Contains(err.Error(), "redis") {
		t.Fatalf("KPIEnv error = %v, want a redis error", err)
	}
}

func TestKPIEnvPlainHTTP(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Hosts = kobov1alpha1.HostsSpec{KPI: "http://kf.local", Kobocat: "http://kc.local", Enketo: "http://ee.local"}
	env, err := KPIEnv(kt, sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	if env.Config["PUBLIC_REQUEST_SCHEME"] != "http" {
		t.Errorf("PUBLIC_REQUEST_SCHEME = %q, want http", env.Config["PUBLIC_REQUEST_SCHEME"])
	}
}

func TestEnketoEnv(t *testing.T) {
	env, err := EnketoEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	secret := map[string]string{
		"ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY": testEnketoKey,
		"ENKETO_REDIS_MAIN_URL":                      testEnketoDB0,
		"ENKETO_REDIS_CACHE_URL":                     testEnketoDB0,
	}
	for k, v := range secret {
		if env.Secret[k] != v {
			t.Errorf("Secret[%s] = %q, want %q", k, env.Secret[k], v)
		}
	}
	if env.Config["ENKETO_CSP_ENABLED"] != "true" {
		t.Errorf("ENKETO_CSP_ENABLED = %q, want the chart's default true", env.Config["ENKETO_CSP_ENABLED"])
	}
	if env.Config["ENKETO_WIDGETS_0"] != "note" {
		t.Errorf("ENKETO_WIDGETS_0 = %q, want the chart's widget list", env.Config["ENKETO_WIDGETS_0"])
	}
}

func TestEnketoDefaultsAreCopied(t *testing.T) {
	env, err := EnketoEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	env.Config["ENKETO_APP_NAME"] = "changed"
	again, err := EnketoEnv(sampleKobo(), sampleInputs())
	if err != nil {
		t.Fatal(err)
	}
	if again.Config["ENKETO_APP_NAME"] == "changed" {
		t.Fatal("EnketoEnv returns the shared defaults map; a caller's change leaks into every install")
	}
}
