package kobo

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

const testHash = "h-kpi"

var testHashes = Hashes{KPI: testHash, KPIWeb: "h-web", Enketo: "h-enketo"}

func deploymentNamed(t *testing.T, wls []Workload, name string) *appsv1.Deployment {
	t.Helper()
	for _, wl := range wls {
		if wl.Deployment.Name == name {
			return wl.Deployment
		}
	}
	t.Fatalf("no Deployment %s", name)
	return nil
}

func TestWorkloadsNames(t *testing.T) {
	wls := Workloads(sampleKobo(), testHashes)
	names := make([]string, 0, len(wls))
	for _, wl := range wls {
		names = append(names, wl.Deployment.Name)
	}
	want := []string{"kobo-kpi", "kobo-worker-main", "kobo-worker-low-priority", "kobo-worker-kobocat",
		"kobo-worker-long-running", "kobo-beat", "kobo-enketo"}
	if !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}

	kt := sampleKobo()
	kt.Spec.Components.Flower.Enabled = true
	if wls := Workloads(kt, testHashes); wls[len(wls)-1].Deployment.Name != "kobo-flower" {
		t.Errorf("Flower enabled but not built")
	}
}

// The traps from scolah-operator: every probe has a real timeout, every container a memory
// limit, and no pod gets service-link variables.
func TestEveryPodIsSafeByDefault(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Components.Flower.Enabled = true
	for _, wl := range Workloads(kt, testHashes) {
		pod := wl.Deployment.Spec.Template.Spec
		if ptr.Deref(pod.EnableServiceLinks, true) {
			t.Errorf("%s: service links enabled", wl.Deployment.Name)
		}
		arch := pod.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0]
		if arch.Key != corev1.LabelArchStable || !slices.Equal(arch.Values, []string{"amd64"}) {
			t.Errorf("%s: default affinity is not amd64-only", wl.Deployment.Name)
		}
		if wl.Deployment.Spec.Template.Annotations[ConfigHashAnnotation] == "" {
			t.Errorf("%s: no config hash", wl.Deployment.Name)
		}
		for _, c := range pod.Containers {
			if c.Resources.Limits.Memory().IsZero() {
				t.Errorf("%s/%s: no memory limit", wl.Deployment.Name, c.Name)
			}
			for _, p := range []*corev1.Probe{c.StartupProbe, c.LivenessProbe, c.ReadinessProbe} {
				if p != nil && p.TimeoutSeconds < 5 {
					t.Errorf("%s/%s: probe timeout %ds", wl.Deployment.Name, c.Name, p.TimeoutSeconds)
				}
			}
		}
	}
}

func TestBeatIsASingleton(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Version.KPI = "2.025.10a"
	d := deploymentNamed(t, Workloads(kt, testHashes), "kobo-beat")
	if d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || ptr.Deref(d.Spec.Replicas, 0) != 1 {
		t.Errorf("beat must be one replica with Recreate, got %v %v", d.Spec.Strategy.Type, d.Spec.Replicas)
	}
	if cmd := strings.Join(d.Spec.Template.Spec.Containers[0].Command, " "); !strings.Contains(cmd, "django_celery_beat.schedulers:DatabaseScheduler") {
		t.Errorf("beat on an old KPI uses the wrong scheduler: %s", cmd)
	}
}

func TestReplicasAndAutoscaling(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Components.KPI.Replicas = new(int32(3))
	kt.Spec.Components.Workers.Main.Autoscaling = &kobov1alpha1.AutoscalingSpec{MinReplicas: 1, MaxReplicas: 5, TargetCPU: new(int32(80))}
	wls := Workloads(kt, testHashes)
	if r := deploymentNamed(t, wls, "kobo-kpi").Spec.Replicas; ptr.Deref(r, 0) != 3 {
		t.Errorf("kpi replicas = %v, want 3", r)
	}
	if r := deploymentNamed(t, wls, "kobo-enketo").Spec.Replicas; ptr.Deref(r, 0) != 1 {
		t.Errorf("enketo replicas = %v, want the default 1", r)
	}
	// Left unset so the HPA's choice survives each reconcile.
	if r := deploymentNamed(t, wls, "kobo-worker-main").Spec.Replicas; r != nil {
		t.Errorf("autoscaled worker has replicas %d", *r)
	}

	hpa := HPA(deploymentNamed(t, wls, "kobo-worker-main"), kt.Spec.Components.Workers.Main.Autoscaling)
	if hpa.Spec.ScaleTargetRef.Name != "kobo-worker-main" || len(hpa.Spec.Metrics) != 1 || hpa.Spec.Metrics[0].Resource.Name != corev1.ResourceCPU {
		t.Errorf("unexpected HPA %+v", hpa.Spec)
	}
}

func TestExtraEnvReplacesByName(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Components.KPI.ExtraEnv = []corev1.EnvVar{{Name: "UWSGI_HARAKIRI", Value: "300"}, {Name: "EXTRA", Value: "1"}}
	env := deploymentNamed(t, Workloads(kt, testHashes), "kobo-kpi").Spec.Template.Spec.Containers[0].Env
	want := []corev1.EnvVar{{Name: "UWSGI_HARAKIRI", Value: "300"}, {Name: "EXTRA", Value: "1"}}
	if !slices.Equal(env, want) {
		t.Errorf("got %v, want %v", env, want)
	}
}

func TestMediaMountsFollowStorage(t *testing.T) {
	kt := sampleKobo()
	web := deploymentNamed(t, Workloads(kt, testHashes), "kobo-kpi").Spec.Template.Spec
	if web.Volumes[0].PersistentVolumeClaim.ClaimName != "kobo-media" {
		t.Errorf("filesystem storage without the media claim")
	}
	nginx := web.Containers[1]
	if i := slices.IndexFunc(nginx.VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == KobocatMediaRoot }); i < 0 || !nginx.VolumeMounts[i].ReadOnly {
		t.Errorf("nginx does not mount KoboCAT media read-only for /protected/")
	}
	if c := MediaClaim(kt); c.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Errorf("media claim is %v, want ReadWriteMany", c.Spec.AccessModes)
	}

	kt.Spec.Storage = kobov1alpha1.StorageSpec{S3: &kobov1alpha1.S3Storage{Bucket: testBucket}}
	for _, wl := range Workloads(kt, testHashes) {
		for _, v := range wl.Deployment.Spec.Template.Spec.Volumes {
			if v.Name == mediaVolume {
				t.Errorf("%s mounts media with S3 storage", wl.Deployment.Name)
			}
		}
	}
}

func TestIngress(t *testing.T) {
	kt := sampleKobo()
	if Ingress(kt) != nil {
		t.Fatal("Ingress built without spec.networking.ingress")
	}
	kt.Spec.Networking.Ingress = &kobov1alpha1.IngressSpec{ClassName: new("nginx"), TLSSecretName: "tls"}
	kt.Spec.Hosts.Kobocat = kt.Spec.Hosts.KPI
	ing := Ingress(kt)
	got := make([]string, 0, len(ing.Spec.Rules))
	for _, r := range ing.Spec.Rules {
		got = append(got, r.Host+"->"+r.HTTP.Paths[0].Backend.Service.Name)
	}
	want := []string{"kf.example.org->kobo-kpi", "ee.example.org->kobo-enketo"}
	if !slices.Equal(got, want) {
		t.Errorf("rules %v, want %v", got, want)
	}
	if !slices.Equal(ing.Spec.TLS[0].Hosts, []string{"kf.example.org", "ee.example.org"}) {
		t.Errorf("TLS hosts %v", ing.Spec.TLS[0].Hosts)
	}
}

func TestPDBSelectsTheDeployment(t *testing.T) {
	d := deploymentNamed(t, Workloads(sampleKobo(), testHashes), "kobo-enketo")
	pdb := PDB(d, &kobov1alpha1.PodDisruptionBudgetSpec{MinAvailable: intstr.FromInt32(1)})
	if pdb.Spec.Selector.MatchLabels[LabelComponent] != componentEnketo {
		t.Errorf("PDB selector %v", pdb.Spec.Selector)
	}
}

func TestHashIsStableAndSensitive(t *testing.T) {
	a := Hash(map[string]string{"A": "1", "B": "2"}, map[string]string{"C": "3"})
	if a != Hash(map[string]string{"B": "2", "A": "1"}, map[string]string{"C": "3"}) {
		t.Error("hash depends on map order")
	}
	if a == Hash(map[string]string{"A": "1", "B": "2", "C": "3"}) {
		t.Error("moving a key between maps does not change the hash")
	}
	if a == Hash(map[string]string{"A": "1", "B": "x"}, map[string]string{"C": "3"}) {
		t.Error("changing a value does not change the hash")
	}
}
