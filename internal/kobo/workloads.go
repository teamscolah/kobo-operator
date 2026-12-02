package kobo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

const (
	KPIImage    = "kobotoolbox/kpi"
	EnketoImage = "kobotoolbox/enketo-express-extra-widgets"
	NginxImage  = "nginx:1.31"

	// ConfigHashAnnotation on a pod template changes whenever the environment or files it reads
	// change, which is what rolls the pods.
	ConfigHashAnnotation = "kobo.scolah.com/config-hash"

	LabelName      = "app.kubernetes.io/name"
	LabelInstance  = "app.kubernetes.io/instance"
	LabelComponent = "app.kubernetes.io/component"
	appName        = "kobotoolbox"

	kpiUID           = 1000
	portNameHTTP     = "http"
	staticVolume     = "static"
	filesVolume      = "files"
	mediaVolume      = "media"
	nginxConfVolume  = "nginx-conf"
	celeryPingProbe  = "celery -A kobo inspect ping -d kpi_main_worker@$HOSTNAME | grep -q OK"
	workerHostname   = "--hostname=kpi_main_worker@%h"
	componentKPI     = "kpi"
	componentEnketo  = "enketo"
	componentBeat    = "beat"
	componentFlower  = "flower"
	componentWorkers = "worker"
	poolKobocat      = "kobocat"
)

// Workload is one Deployment and the spec fields that decide its HPA and PDB.
type Workload struct {
	Deployment *appsv1.Deployment
	Scaling    *kobov1alpha1.ScalableComponent
}

// Hashes are the config hashes stamped on pod templates.
type Hashes struct {
	KPI, KPIWeb, Enketo string
}

func Hash(maps ...map[string]string) string {
	h := sha256.New()
	for _, m := range maps {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			h.Write([]byte(strconv.Quote(k) + "=" + strconv.Quote(m[k]) + "\n"))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func KPIEnvName(kt *kobov1alpha1.KoboToolbox) string    { return kt.Name + "-kpi-env" }
func EnketoEnvName(kt *kobov1alpha1.KoboToolbox) string { return kt.Name + "-enketo-env" }
func KPIFilesName(kt *kobov1alpha1.KoboToolbox) string  { return kt.Name + "-kpi-files" }
func MediaClaimName(kt *kobov1alpha1.KoboToolbox) string {
	return kt.Name + "-media"
}
func FlowerName(kt *kobov1alpha1.KoboToolbox) string { return kt.Name + "-flower" }

func SelectorLabels(kt *kobov1alpha1.KoboToolbox, component string) map[string]string {
	return map[string]string{LabelName: appName, LabelInstance: kt.Name, LabelComponent: component}
}

// Workloads are every Deployment the spec asks for, Flower only when enabled.
func Workloads(kt *kobov1alpha1.KoboToolbox, h Hashes) []Workload {
	c := &kt.Spec.Components
	w := &c.Workers
	out := []Workload{
		{kpiWeb(kt, h), &c.KPI},
		{worker(kt, "main", "kpi_queue", &w.Main.Component, h, true), &w.Main},
		{worker(kt, "low-priority", "kpi_low_priority_queue", &w.LowPriority.Component, h, true), &w.LowPriority},
		{worker(kt, poolKobocat, "kobocat_queue", &w.Kobocat.Component, h, true), &w.Kobocat},
		{worker(kt, "long-running", "kpi_long_running_tasks_queue", &w.LongRunning.Component, h, false), &w.LongRunning},
		{beat(kt, h), nil},
		{enketo(kt, h), &c.Enketo},
	}
	if c.Flower.Enabled {
		out = append(out, Workload{flower(kt, h), nil})
	}
	for _, wl := range out {
		if wl.Scaling != nil && wl.Scaling.Autoscaling == nil {
			wl.Deployment.Spec.Replicas = new(ptr.Deref(wl.Scaling.Replicas, 1))
		}
	}
	return out
}

func kpiWeb(kt *kobov1alpha1.KoboToolbox, h Hashes) *appsv1.Deployment {
	spec := &kt.Spec.Components.KPI.Component
	backend := kpiContainer(kt, "backend", spec, defaultKPIResources)
	backend.Command = []string{"/srv/init/" + UWSGIScriptKey}
	backend.Env = mergeEnv([]corev1.EnvVar{{Name: "UWSGI_HARAKIRI", Value: strconv.Itoa(RequestTimeout)}}, spec.ExtraEnv)
	backend.Ports = []corev1.ContainerPort{{Name: "uwsgi", ContainerPort: UWSGIPort}}
	health := &corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/service_health/minimal/", Port: intstr.FromInt32(UWSGIPort)}}
	backend.StartupProbe = &corev1.Probe{ProbeHandler: *health, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 30}
	backend.LivenessProbe = &corev1.Probe{ProbeHandler: *health, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3}
	backend.VolumeMounts = append(backend.VolumeMounts,
		corev1.VolumeMount{Name: staticVolume, MountPath: "/srv/static"},
		corev1.VolumeMount{Name: filesVolume, MountPath: "/srv/init"},
	)

	nginx := corev1.Container{
		Name:  "nginx",
		Image: NginxImage,
		Env: []corev1.EnvVar{
			{Name: "NGINX_ENTRYPOINT_LOCAL_RESOLVERS", Value: "1"},
			{Name: "NGINX_ENVSUBST_FILTER", Value: "^NGINX_LOCAL_RESOLVERS$"},
		},
		Ports: []corev1.ContainerPort{{Name: portNameHTTP, ContainerPort: NginxPort}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path: "/service_health/minimal/", Port: intstr.FromString(portNameHTTP),
			}},
			PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
		},
		Resources: defaultNginxResources,
		VolumeMounts: []corev1.VolumeMount{
			{Name: staticVolume, MountPath: "/static", ReadOnly: true},
			{Name: filesVolume, MountPath: "/etc/nginx/templates", ReadOnly: true},
			{Name: nginxConfVolume, MountPath: "/etc/nginx/conf.d"},
		},
	}
	if kt.Spec.Storage.Filesystem != nil {
		nginx.VolumeMounts = append(nginx.VolumeMounts,
			corev1.VolumeMount{Name: mediaVolume, MountPath: KobocatMediaRoot, SubPath: poolKobocat, ReadOnly: true})
	}

	pod := podSpec(kt, spec, backend, nginx)
	pod.TerminationGracePeriodSeconds = new(int64(RequestTimeout + 10))
	pod.TopologySpreadConstraints = spread(kt, componentKPI)
	pod.Volumes = append(pod.Volumes,
		corev1.Volume{Name: staticVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		corev1.Volume{Name: nginxConfVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		corev1.Volume{Name: filesVolume, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: KPIFilesName(kt)},
			DefaultMode:          new(int32(0o755)),
		}}},
	)
	return deployment(kt, kt.Name+"-kpi", componentKPI, h.KPIWeb, pod)
}

func worker(kt *kobov1alpha1.KoboToolbox, pool, queue string, spec *kobov1alpha1.Component, h Hashes, probe bool) *appsv1.Deployment {
	c := kpiContainer(kt, "worker", spec, workerResources[pool])
	c.Command = celeryCmd("worker", "--queues="+queue, "-l", "info", workerHostname)
	if probe {
		// A ping round-trips through the broker; the 1 s default timeout would kill healthy workers.
		c.LivenessProbe = &corev1.Probe{
			ProbeHandler:        corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"bash", "-c", celeryPingProbe}}},
			InitialDelaySeconds: 10, PeriodSeconds: 60, TimeoutSeconds: 30, FailureThreshold: 3,
		}
	}
	component := componentWorkers + "-" + pool
	return deployment(kt, kt.Name+"-"+component, component, h.KPI, podSpec(kt, spec, c))
}

func beat(kt *kobov1alpha1.KoboToolbox, h Hashes) *appsv1.Deployment {
	spec := &kt.Spec.Components.Beat
	c := kpiContainer(kt, componentBeat, spec, defaultBeatResources)
	c.Command = celeryCmd("beat", "-l", "info", "--pidfile=/tmp/celery_beat.pid",
		"--scheduler", BeatScheduler(kt.Spec.Version.KPI))
	d := deployment(kt, kt.Name+"-beat", componentBeat, h.KPI, podSpec(kt, spec, c))
	d.Spec.Replicas = new(int32(1))
	d.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	return d
}

func flower(kt *kobov1alpha1.KoboToolbox, h Hashes) *appsv1.Deployment {
	spec := &kt.Spec.Components.Flower.Component
	c := kpiContainer(kt, componentFlower, spec, defaultFlowerResources)
	c.Command = celeryCmd("flower")
	c.Ports = []corev1.ContainerPort{{Name: portNameHTTP, ContainerPort: FlowerPort}}
	d := deployment(kt, FlowerName(kt), componentFlower, h.KPI, podSpec(kt, spec, c))
	d.Spec.Replicas = new(int32(1))
	return d
}

func enketo(kt *kobov1alpha1.KoboToolbox, h Hashes) *appsv1.Deployment {
	spec := &kt.Spec.Components.Enketo.Component
	health := corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/connection", Port: intstr.FromString(portNameHTTP)}}
	c := corev1.Container{
		Name:  componentEnketo,
		Image: EnketoImage + ":" + kt.Spec.Version.Enketo,
		EnvFrom: append([]corev1.EnvFromSource{
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: EnketoEnvName(kt)}}},
			{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: EnketoEnvName(kt)}}},
		}, spec.EnvFrom...),
		Env:            mergeEnv(nil, spec.ExtraEnv),
		Ports:          []corev1.ContainerPort{{Name: portNameHTTP, ContainerPort: EnketoPort}},
		StartupProbe:   &corev1.Probe{ProbeHandler: health, PeriodSeconds: 5, TimeoutSeconds: 5, FailureThreshold: 24},
		LivenessProbe:  &corev1.Probe{ProbeHandler: health, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3},
		ReadinessProbe: &corev1.Probe{ProbeHandler: health, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3},
		Resources:      resourcesOr(spec, defaultEnketoResources),
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
		},
	}
	pod := podSpec(kt, spec, c)
	pod.TopologySpreadConstraints = spread(kt, componentEnketo)
	return deployment(kt, kt.Name+"-enketo", componentEnketo, h.Enketo, pod)
}

// kpiContainer is the base for every pod that runs the KPI image, so a fix to the environment or
// mounts reaches web, workers, beat and Flower alike.
func kpiContainer(kt *kobov1alpha1.KoboToolbox, name string, spec *kobov1alpha1.Component, defaults corev1.ResourceRequirements) corev1.Container {
	c := corev1.Container{
		Name:  name,
		Image: KPIImage + ":" + kt.Spec.Version.KPI,
		EnvFrom: append([]corev1.EnvFromSource{
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: KPIEnvName(kt)}}},
			{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: KPIEnvName(kt)}}},
		}, spec.EnvFrom...),
		Env:       mergeEnv(nil, spec.ExtraEnv),
		Resources: resourcesOr(spec, defaults),
		SecurityContext: &corev1.SecurityContext{
			RunAsNonRoot:             new(true),
			RunAsUser:                new(int64(kpiUID)),
			AllowPrivilegeEscalation: new(false),
		},
	}
	if kt.Spec.Storage.Filesystem != nil {
		c.VolumeMounts = []corev1.VolumeMount{
			{Name: mediaVolume, MountPath: KPIMediaRoot, SubPath: "kpi"},
			{Name: mediaVolume, MountPath: KobocatMediaRoot, SubPath: poolKobocat},
		}
	}
	return c
}

func celeryCmd(args ...string) []string {
	return append([]string{"celery", "-A", "kobo"}, args...)
}

func podSpec(kt *kobov1alpha1.KoboToolbox, spec *kobov1alpha1.Component, containers ...corev1.Container) corev1.PodSpec {
	pod := corev1.PodSpec{
		Containers: containers,
		// Service links would inject e.g. KOBO_KPI_PORT=tcp://... into every pod.
		EnableServiceLinks:           new(false),
		AutomountServiceAccountToken: new(false),
		ImagePullSecrets:             kt.Spec.ImagePullSecrets,
		NodeSelector:                 spec.NodeSelector,
		Affinity:                     spec.Affinity,
		Tolerations:                  spec.Tolerations,
		SecurityContext:              &corev1.PodSecurityContext{FSGroup: new(int64(kpiUID))},
	}
	if pod.Affinity == nil {
		pod.Affinity = amd64Only()
	}
	if kt.Spec.Storage.Filesystem != nil {
		pod.Volumes = []corev1.Volume{{Name: mediaVolume, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: MediaClaimName(kt)},
		}}}
	}
	return pod
}

func deployment(kt *kobov1alpha1.KoboToolbox, name, component, hash string, pod corev1.PodSpec) *appsv1.Deployment {
	labels := SelectorLabels(kt, component)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kt.Namespace},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: map[string]string{ConfigHashAnnotation: hash}},
				Spec:       pod,
			},
		},
	}
}

func amd64Only() *corev1.Affinity {
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: corev1.LabelArchStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"amd64"},
			}},
		}}},
	}}
}

func spread(kt *kobov1alpha1.KoboToolbox, component string) []corev1.TopologySpreadConstraint {
	return []corev1.TopologySpreadConstraint{{
		MaxSkew:           1,
		TopologyKey:       corev1.LabelHostname,
		WhenUnsatisfiable: corev1.ScheduleAnyway,
		LabelSelector:     &metav1.LabelSelector{MatchLabels: SelectorLabels(kt, component)},
	}}
}

// mergeEnv lets extra replace a base variable by name instead of adding a duplicate.
func mergeEnv(base, extra []corev1.EnvVar) []corev1.EnvVar {
	out := slices.Clone(base)
	for _, e := range extra {
		if i := slices.IndexFunc(out, func(b corev1.EnvVar) bool { return b.Name == e.Name }); i >= 0 {
			out[i] = e
		} else {
			out = append(out, e)
		}
	}
	return out
}

func resourcesOr(spec *kobov1alpha1.Component, defaults corev1.ResourceRequirements) corev1.ResourceRequirements {
	if spec.Resources != nil {
		return *spec.Resources
	}
	return defaults
}

func Services(kt *kobov1alpha1.KoboToolbox) []*corev1.Service {
	out := []*corev1.Service{
		service(kt, KPIServiceName(kt), componentKPI),
		service(kt, EnketoServiceName(kt), componentEnketo),
	}
	if kt.Spec.Components.Flower.Enabled {
		out = append(out, service(kt, FlowerName(kt), componentFlower))
	}
	return out
}

func service(kt *kobov1alpha1.KoboToolbox, name, component string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kt.Namespace},
		Spec: corev1.ServiceSpec{
			Selector: SelectorLabels(kt, component),
			Ports: []corev1.ServicePort{{
				Name: portNameHTTP, Port: 80, TargetPort: intstr.FromString(portNameHTTP), Protocol: corev1.ProtocolTCP,
			}},
		},
	}
}

// Ingress routes the KPI and KoboCAT hosts to KPI's nginx and the Enketo host to Enketo.
func Ingress(kt *kobov1alpha1.KoboToolbox) *networkingv1.Ingress {
	spec := kt.Spec.Networking.Ingress
	if spec == nil {
		return nil
	}
	var hosts []string
	var rules []networkingv1.IngressRule
	for _, r := range []struct {
		url     kobov1alpha1.PublicURL
		service string
	}{
		{kt.Spec.Hosts.KPI, KPIServiceName(kt)},
		{kt.Spec.Hosts.Kobocat, KPIServiceName(kt)},
		{kt.Spec.Hosts.Enketo, EnketoServiceName(kt)},
	} {
		host := hostname(r.url)
		if slices.Contains(hosts, host) {
			continue
		}
		hosts = append(hosts, host)
		rules = append(rules, networkingv1.IngressRule{
			Host: host,
			IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{
				Paths: []networkingv1.HTTPIngressPath{{
					Path:     "/",
					PathType: ptr.To(networkingv1.PathTypePrefix),
					Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
						Name: r.service, Port: networkingv1.ServiceBackendPort{Name: portNameHTTP},
					}},
				}},
			}},
		})
	}
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: kt.Name, Namespace: kt.Namespace, Annotations: spec.Annotations},
		Spec:       networkingv1.IngressSpec{IngressClassName: spec.ClassName, Rules: rules},
	}
	if spec.TLSSecretName != "" {
		ing.Spec.TLS = []networkingv1.IngressTLS{{Hosts: hosts, SecretName: spec.TLSSecretName}}
	}
	return ing
}

func HPA(d *appsv1.Deployment, a *kobov1alpha1.AutoscalingSpec) *autoscalingv2.HorizontalPodAutoscaler {
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: d.Name, Namespace: d.Namespace},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: d.Name},
			MinReplicas:    new(a.MinReplicas),
			MaxReplicas:    a.MaxReplicas,
		},
	}
	for name, target := range map[corev1.ResourceName]*int32{corev1.ResourceCPU: a.TargetCPU, corev1.ResourceMemory: a.TargetMemory} {
		if target == nil {
			continue
		}
		hpa.Spec.Metrics = append(hpa.Spec.Metrics, autoscalingv2.MetricSpec{
			Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricSource{
				Name:   name,
				Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: target},
			},
		})
	}
	slices.SortFunc(hpa.Spec.Metrics, func(a, b autoscalingv2.MetricSpec) int {
		return cmp.Compare(a.Resource.Name, b.Resource.Name)
	})
	return hpa
}

func PDB(d *appsv1.Deployment, p *kobov1alpha1.PodDisruptionBudgetSpec) *policyv1.PodDisruptionBudget {
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Name: d.Name, Namespace: d.Namespace},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: new(p.MinAvailable),
			Selector:     d.Spec.Selector.DeepCopy(),
		},
	}
}

func MediaClaim(kt *kobov1alpha1.KoboToolbox) *corev1.PersistentVolumeClaim {
	fs := kt.Spec.Storage.Filesystem
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: MediaClaimName(kt), Namespace: kt.Namespace},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			StorageClassName: fs.StorageClassName,
			Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: fs.Size}},
		},
	}
}

func hostname(u kobov1alpha1.PublicURL) string {
	parsed, err := parsePublicURL("", u)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func resources(reqCPU, reqMem, limCPU, limMem string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(reqCPU), corev1.ResourceMemory: resource.MustParse(reqMem)},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(limCPU), corev1.ResourceMemory: resource.MustParse(limMem)},
	}
}

// Defaults are the Helm chart's.
var (
	defaultKPIResources    = resources("100m", "900Mi", "1000m", "1100Mi")
	defaultNginxResources  = resources("1m", "32Mi", "100m", "250Mi")
	defaultBeatResources   = resources("50m", "200Mi", "800m", "400Mi")
	defaultEnketoResources = resources("500m", "256Mi", "1000m", "512Mi")
	defaultFlowerResources = resources("50m", "256Mi", "500m", "512Mi")
	workerResources        = map[string]corev1.ResourceRequirements{
		"main":         resources("400m", "700Mi", "2000m", "1400Mi"),
		"low-priority": resources("300m", "280Mi", "1000m", "800Mi"),
		poolKobocat:    resources("400m", "700Mi", "2000m", "1400Mi"),
		"long-running": resources("500m", "500Mi", "2000m", "2000Mi"),
	}
)
