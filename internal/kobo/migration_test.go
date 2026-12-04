package kobo

import (
	"slices"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const testMongoURL = "mongodb://u:p@mongo:27017/formhub"

func migrationEnv() Env {
	return Env{
		Config: map[string]string{"KOBOFORM_URL": "https://kf.example.org"},
		Secret: map[string]string{
			"DATABASE_URL":      "postgis://kobo:p@pg.internal:5432/koboform",
			"KC_DATABASE_URL":   "postgis://kobo:p@pg.internal:5432/kobocat",
			"MONGO_DB_URL":      testMongoURL,
			"CELERY_BROKER_URL": "redis://:r@redis:6379/2",
		},
	}
}

func TestMigrationHash(t *testing.T) {
	kt := sampleKobo()
	base := MigrationHash(kt, migrationEnv())

	if got := MigrationHash(kt, migrationEnv()); got != base {
		t.Errorf("hash is not stable: %s != %s", got, base)
	}

	upgraded := sampleKobo()
	upgraded.Spec.Version.KPI = "2.026.08a"
	if MigrationHash(upgraded, migrationEnv()) == base {
		t.Error("a new KPI version must change the hash")
	}

	moved := migrationEnv()
	moved.Secret["KC_DATABASE_URL"] = "postgis://kobo:p@pg2.internal:5432/kobocat"
	if MigrationHash(kt, moved) == base {
		t.Error("a new database URL must change the hash")
	}

	unrelated := migrationEnv()
	unrelated.Config["KOBOFORM_URL"] = "https://forms.example.org"
	unrelated.Secret["MONGO_DB_URL"] = "mongodb://u:rotated@mongo:27017/formhub"
	if MigrationHash(kt, unrelated) != base {
		t.Error("settings the migration does not read must not change the hash")
	}

	newEnketo := sampleKobo()
	newEnketo.Spec.Version.Enketo = "9.9.9"
	if MigrationHash(newEnketo, migrationEnv()) != base {
		t.Error("the Enketo version must not change the hash")
	}
}

func TestMigrationJob(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
	kt.Spec.Components.KPI.ExtraEnv = []corev1.EnvVar{{Name: "SKIP_HEAVY_MIGRATIONS", Value: "True"}}
	hash := MigrationHash(kt, migrationEnv())
	job := MigrationJob(kt, hash)

	if job.Name != MigrationJobName(kt, hash) || job.Namespace != kt.Namespace {
		t.Errorf("job is %s/%s", job.Namespace, job.Name)
	}
	if len(job.Name) > 63 {
		t.Errorf("job name %q is longer than a label value may be", job.Name)
	}
	if job.Labels[LabelComponent] != ComponentMigration {
		t.Errorf("labels = %v", job.Labels)
	}
	if job.Annotations[ConfigHashAnnotation] != hash {
		t.Errorf("annotations = %v", job.Annotations)
	}
	if job.Spec.ActiveDeadlineSeconds != nil {
		t.Error("a migration must have no deadline unless one is set")
	}
	if job.Spec.TTLSecondsAfterFinished != nil {
		t.Error("the Job must be kept for its logs")
	}

	pod := job.Spec.Template.Spec
	if pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %s", pod.RestartPolicy)
	}
	if !slices.Equal(pod.ImagePullSecrets, kt.Spec.ImagePullSecrets) {
		t.Errorf("imagePullSecrets = %v", pod.ImagePullSecrets)
	}
	if pod.EnableServiceLinks == nil || *pod.EnableServiceLinks {
		t.Error("service links must be off")
	}
	c := pod.Containers[0]
	if c.Image != KPIImage+":"+kt.Spec.Version.KPI {
		t.Errorf("image = %s", c.Image)
	}
	if !slices.Equal(c.Command, []string{"./scripts/migrate.sh"}) {
		t.Errorf("command = %v", c.Command)
	}
	if c.EnvFrom[0].SecretRef.Name != KPIEnvName(kt) || c.EnvFrom[1].ConfigMapRef.Name != KPIEnvName(kt) {
		t.Errorf("envFrom = %v", c.EnvFrom)
	}
	if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == "SKIP_HEAVY_MIGRATIONS" }) {
		t.Error("the KPI component's extraEnv must reach the migration")
	}
	if c.Resources.Limits.Memory().IsZero() {
		t.Error("the migration container needs a memory limit")
	}

	kt.Spec.Migration.Deadline = &metav1.Duration{Duration: 2 * time.Hour}
	job = MigrationJob(kt, hash)
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 7200 {
		t.Errorf("activeDeadlineSeconds = %v", job.Spec.ActiveDeadlineSeconds)
	}
}

func TestMigrationJobNameFitsLongInstanceNames(t *testing.T) {
	kt := sampleKobo()
	kt.Name = "a-very-long-kobotoolbox-name-that-goes-on-and-on-and-on"
	name := MigrationJobName(kt, MigrationHash(kt, migrationEnv()))
	if len(name) > 63 {
		t.Errorf("%q is %d characters", name, len(name))
	}
	other := MigrationJobName(kt, "0123456789abcdef")
	if other == name {
		t.Error("different hashes must give different Job names")
	}
}

func TestMigrationState(t *testing.T) {
	now := metav1.Now()
	cases := []struct {
		name   string
		status batchv1.JobStatus
		want   JobState
	}{
		{"new", batchv1.JobStatus{}, JobRunning},
		{"running", batchv1.JobStatus{Active: 1, StartTime: &now}, JobRunning},
		{"complete", batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}, JobSucceeded},
		{"failed", batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}}, JobFailed},
		{"failure target", batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue}}}, JobFailed},
	}
	for _, c := range cases {
		if got := MigrationState(&batchv1.Job{Status: c.status}); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDatabaseEndpoints(t *testing.T) {
	got, err := DatabaseEndpoints(migrationEnv())
	if err != nil {
		t.Fatal(err)
	}
	want := []Endpoint{
		{Name: "Postgres", Addresses: []string{"pg.internal:5432"}},
		{Name: "MongoDB", Addresses: []string{"mongo:27017"}},
		{Name: "Redis", Addresses: []string{"redis:6379"}},
	}
	if !slices.EqualFunc(got, want, endpointEqual) {
		t.Errorf("got %v, want %v", got, want)
	}

	env := migrationEnv()
	env.Secret["KC_DATABASE_URL"] = "postgis://kobo:p@pg2.internal/kobocat"
	env.Secret["MONGO_DB_URL"] = "mongodb://u:p@m1:27017,m2,m3:27018/formhub?replicaSet=rs0"
	env.Secret["CELERY_BROKER_URL"] = "rediss://:r@cache.example.org/2"
	got, err = DatabaseEndpoints(env)
	if err != nil {
		t.Fatal(err)
	}
	want = []Endpoint{
		{Name: "Postgres", Addresses: []string{"pg.internal:5432"}},
		{Name: "Postgres (KoboCAT)", Addresses: []string{"pg2.internal:5432"}},
		{Name: "MongoDB", Addresses: []string{"m1:27017", "m2:27017", "m3:27018"}},
		{Name: "Redis", Addresses: []string{"cache.example.org:6379"}},
	}
	if !slices.EqualFunc(got, want, endpointEqual) {
		t.Errorf("got %v, want %v", got, want)
	}

	env.Secret["MONGO_DB_URL"] = "mongodb+srv://u:p@cluster0.example.net/formhub"
	got, err = DatabaseEndpoints(env)
	if err != nil {
		t.Fatal(err)
	}
	if mongo := got[2]; mongo.SRV != "cluster0.example.net" || len(mongo.Addresses) != 0 {
		t.Errorf("SRV endpoint = %+v", mongo)
	}

	env.Secret["DATABASE_URL"] = "::not a url"
	if _, err := DatabaseEndpoints(env); err == nil {
		t.Error("an unparseable URL must be an error")
	}
}

func endpointEqual(a, b Endpoint) bool {
	return a.Name == b.Name && a.SRV == b.SRV && slices.Equal(a.Addresses, b.Addresses)
}
