package kobo

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

const (
	ComponentMigration = "migrate"

	migrationBackoffLimit = 2
	maxJobNameLength      = 63
	jobHashLength         = 10
)

// MigrationHash covers what decides whether the databases need migrating: the KPI version and the
// two Postgres URLs. Other settings change without a migration.
func MigrationHash(kt *kobov1alpha1.KoboToolbox, kpiEnv Env) string {
	return Hash(
		map[string]string{"kpi": kt.Spec.Version.KPI},
		map[string]string{
			"DATABASE_URL":    kpiEnv.Secret["DATABASE_URL"],
			"KC_DATABASE_URL": kpiEnv.Secret["KC_DATABASE_URL"],
		},
	)
}

// MigrationJobName stays within 63 characters, because the Job's name becomes a label on its pods.
func MigrationJobName(kt *kobov1alpha1.KoboToolbox, hash string) string {
	suffix := "-" + ComponentMigration + "-" + hash[:min(jobHashLength, len(hash))]
	prefix := kt.Name
	if len(prefix)+len(suffix) > maxJobNameLength {
		prefix = strings.TrimRight(prefix[:maxJobNameLength-len(suffix)], "-.")
	}
	return prefix + suffix
}

// MigrationJob runs the KPI image's own migration script with the same environment as the KPI
// pods. It has no TTL, so the last one stays for its logs.
func MigrationJob(kt *kobov1alpha1.KoboToolbox, hash string) *batchv1.Job {
	spec := &kt.Spec.Components.KPI.Component
	c := kpiContainer(kt, ComponentMigration, spec, defaultKPIResources)
	c.Command = []string{"./scripts/migrate.sh"}
	c.VolumeMounts = nil

	pod := podSpec(kt, spec, c)
	pod.Volumes = nil
	pod.RestartPolicy = corev1.RestartPolicyNever

	labels := SelectorLabels(kt, ComponentMigration)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        MigrationJobName(kt, hash),
			Namespace:   kt.Namespace,
			Labels:      labels,
			Annotations: map[string]string{ConfigHashAnnotation: hash},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: new(int32(migrationBackoffLimit)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       pod,
			},
		},
	}
	if d := kt.Spec.Migration.Deadline; d != nil {
		job.Spec.ActiveDeadlineSeconds = new(int64(d.Seconds()))
	}
	return job
}

type JobState int

const (
	JobRunning JobState = iota
	JobSucceeded
	JobFailed
)

// MigrationState counts FailureTarget as failed: the Job controller sets it as soon as the Job
// is going to fail, before its pods have finished terminating.
func MigrationState(job *batchv1.Job) JobState {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return JobSucceeded
		case batchv1.JobFailed, batchv1.JobFailureTarget:
			return JobFailed
		}
	}
	return JobRunning
}

// Endpoint is one database. It is reachable when any of its addresses, or for a mongodb+srv
// URL any address its SRV record lists, accepts a TCP connection.
type Endpoint struct {
	Name      string
	Addresses []string
	SRV       string
}

func DatabaseEndpoints(kpiEnv Env) ([]Endpoint, error) {
	var out []Endpoint
	kpiPG, err := hostPorts(kpiEnv.Secret["DATABASE_URL"], "5432")
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	out = append(out, Endpoint{Name: "Postgres", Addresses: kpiPG})
	kobocatPG, err := hostPorts(kpiEnv.Secret["KC_DATABASE_URL"], "5432")
	if err != nil {
		return nil, fmt.Errorf("KC_DATABASE_URL: %w", err)
	}
	if strings.Join(kobocatPG, ",") != strings.Join(kpiPG, ",") {
		out = append(out, Endpoint{Name: "Postgres (KoboCAT)", Addresses: kobocatPG})
	}

	mongo := kpiEnv.Secret["MONGO_DB_URL"]
	if u, err := url.Parse(mongo); err == nil && u.Scheme == "mongodb+srv" {
		out = append(out, Endpoint{Name: "MongoDB", SRV: u.Hostname()})
	} else {
		addrs, err := hostPorts(mongo, "27017")
		if err != nil {
			return nil, fmt.Errorf("MONGO_DB_URL: %w", err)
		}
		out = append(out, Endpoint{Name: "MongoDB", Addresses: addrs})
	}

	redis, err := hostPorts(kpiEnv.Secret["CELERY_BROKER_URL"], "6379")
	if err != nil {
		return nil, fmt.Errorf("CELERY_BROKER_URL: %w", err)
	}
	return append(out, Endpoint{Name: "Redis", Addresses: redis}), nil
}

// hostPorts reads a comma-separated host list, as in a MongoDB replica-set URL, without relying on
// url.Parse, which rejects more than one port in the host.
func hostPorts(raw, defaultPort string) ([]string, error) {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || scheme == "" {
		return nil, fmt.Errorf("not a URL")
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	var out []string
	for h := range strings.SplitSeq(rest, ",") {
		if h == "" {
			return nil, fmt.Errorf("empty host")
		}
		host, port, err := net.SplitHostPort(h)
		if err != nil {
			host, port = strings.Trim(h, "[]"), defaultPort
		}
		out = append(out, net.JoinHostPort(host, port))
	}
	return out, nil
}
