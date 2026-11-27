package kobo

import (
	"fmt"
	"maps"
	"net/url"
	"strings"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

// S3StorageBackend is the backend KPI expects; its settings swap in their own S3 class for
// anything ending in S3Boto3Storage.
const S3StorageBackend = "storages.backends.s3boto3.S3Boto3Storage"

// Inputs are the values read from the Secrets a KoboToolbox references.
type Inputs struct {
	PostgresUser       string
	PostgresPassword   string
	DatabaseURL        string
	KobocatDatabaseURL string
	MongoURL           string
	RedisURL           string
	DjangoSecretKey    string
	EnketoAPIKey       string
	AWSAccessKeyID     string
	AWSSecretAccessKey string
}

// Env is a component's environment, split by what may be stored in a ConfigMap.
type Env struct {
	Config map[string]string
	Secret map[string]string
}

func KPIServiceName(kt *kobov1alpha1.KoboToolbox) string    { return kt.Name + "-kpi" }
func EnketoServiceName(kt *kobov1alpha1.KoboToolbox) string { return kt.Name + "-enketo" }

func KPIEnv(kt *kobov1alpha1.KoboToolbox, in Inputs) (Env, error) {
	kpiURL, err := parsePublicURL("kpi", kt.Spec.Hosts.KPI)
	if err != nil {
		return Env{}, err
	}
	kobocatURL, err := parsePublicURL("kobocat", kt.Spec.Hosts.Kobocat)
	if err != nil {
		return Env{}, err
	}
	enketoURL, err := parsePublicURL("enketo", kt.Spec.Hosts.Enketo)
	if err != nil {
		return Env{}, err
	}

	config := map[string]string{
		"KOBOFORM_URL":          kpiURL.String(),
		"KOBOCAT_URL":           kobocatURL.String(),
		"ENKETO_URL":            enketoURL.String(),
		"KOBOFORM_INTERNAL_URL": "http://" + KPIServiceName(kt),
		"KOBOCAT_INTERNAL_URL":  "http://" + KPIServiceName(kt),
		"ENKETO_INTERNAL_URL":   "http://" + EnketoServiceName(kt),
		"ENKETO_VERSION":        "Express",
		"PUBLIC_REQUEST_SCHEME": kpiURL.Scheme,
	}
	// Only the KoboCAT hostname is built from these two, for the API docs and the Basic realm.
	if sub, domain, ok := strings.Cut(kobocatURL.Hostname(), "."); ok {
		config["KOBOCAT_PUBLIC_SUBDOMAIN"] = sub
		config["PUBLIC_DOMAIN_NAME"] = domain
	}

	secret := map[string]string{
		"DJANGO_SECRET_KEY": in.DjangoSecretKey,
		"ENKETO_API_KEY":    in.EnketoAPIKey,
		// Deprecated alias that KPI still reads.
		"ENKETO_API_TOKEN": in.EnketoAPIKey,
		"MONGO_DB_URL":     in.MongoURL,
	}

	if err := postgresEnv(kt.Spec.Databases.Postgres, in, secret); err != nil {
		return Env{}, err
	}
	if err := ValidateMongoURL(in.MongoURL); err != nil {
		return Env{}, err
	}
	for key, db := range map[string]int{
		"ENKETO_REDIS_MAIN_URL": RedisDBEnketo,
		"REDIS_SESSION_URL":     RedisDBSession,
		"CELERY_BROKER_URL":     RedisDBBroker,
		"CACHE_URL":             RedisDBCache,
	} {
		u, err := RedisURL(in.RedisURL, db)
		if err != nil {
			return Env{}, err
		}
		secret[key] = u
	}

	if s3 := kt.Spec.Storage.S3; s3 != nil {
		config["DEFAULT_FILE_STORAGE"] = S3StorageBackend
		config["AWS_STORAGE_BUCKET_NAME"] = s3.Bucket
		config["KOBOCAT_DEFAULT_FILE_STORAGE"] = S3StorageBackend
		config["KOBOCAT_AWS_STORAGE_BUCKET_NAME"] = s3.Bucket
		if s3.Region != "" {
			config["AWS_S3_REGION_NAME"] = s3.Region
		}
		if s3.CredentialsSecretRef != nil {
			secret["AWS_ACCESS_KEY_ID"] = in.AWSAccessKeyID
			secret["AWS_SECRET_ACCESS_KEY"] = in.AWSSecretAccessKey
		}
	}

	return Env{Config: config, Secret: secret}, nil
}

func EnketoEnv(kt *kobov1alpha1.KoboToolbox, in Inputs) (Env, error) {
	redis, err := RedisURL(in.RedisURL, RedisDBEnketo)
	if err != nil {
		return Env{}, err
	}
	return Env{
		Config: maps.Clone(enketoDefaults),
		Secret: map[string]string{
			"ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY": in.EnketoAPIKey,
			"ENKETO_REDIS_MAIN_URL":                      redis,
			"ENKETO_REDIS_CACHE_URL":                     redis,
		},
	}, nil
}

func postgresEnv(pg kobov1alpha1.PostgresSpec, in Inputs, secret map[string]string) error {
	if pg.URLSecretRef != nil {
		kpi, err := NormalizePostgresURL(in.DatabaseURL)
		if err != nil {
			return fmt.Errorf("DATABASE_URL: %w", err)
		}
		kobocat, err := NormalizePostgresURL(in.KobocatDatabaseURL)
		if err != nil {
			return fmt.Errorf("KC_DATABASE_URL: %w", err)
		}
		secret["DATABASE_URL"] = kpi
		secret["KC_DATABASE_URL"] = kobocat
		return nil
	}
	secret["DATABASE_URL"] = PostgresURL(pg.Host, pg.Port, pg.KPIDatabase, in.PostgresUser, in.PostgresPassword)
	secret["KC_DATABASE_URL"] = PostgresURL(pg.Host, pg.Port, pg.KobocatDatabase, in.PostgresUser, in.PostgresPassword)
	return nil
}

// parsePublicURL drops a trailing slash: KPI joins paths onto these values.
func parsePublicURL(field string, raw kobov1alpha1.PublicURL) (*url.URL, error) {
	u, err := url.Parse(string(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("hosts.%s %q is not a URL", field, raw)
	}
	u.Path = ""
	u.RawPath = ""
	return u, nil
}
