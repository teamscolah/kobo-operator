package importer

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

func (b *builder) networking() error {
	n := &b.kt.Spec.Networking
	n.TrustedProxyCIDRs = b.v.KPI.Nginx.TrustedProxyCIDRs
	n.OpenRosaOnKobocatOnly = b.v.KPI.Nginx.OpenRosaOnKobocatOnly

	kpi := b.v.KPI.Ingress
	if !kpi.Enabled {
		return nil
	}
	ing := &kobov1alpha1.IngressSpec{Annotations: kpi.Annotations}
	if kpi.ClassName != "" {
		ing.ClassName = new(kpi.ClassName)
	}
	all := map[string]ingressValues{"kpi": kpi, "kobocat": b.v.Kobocat.Ingress, "enketo": b.v.Enketo.Ingress}
	tls := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		i := all[name]
		if !i.Enabled {
			b.warn(fmt.Sprintf("%s.ingress is off in the release; the operator's Ingress serves all three hosts", name))
			continue
		}
		if len(i.Hosts) > 1 {
			b.warn(fmt.Sprintf("%s.ingress lists %d hosts; the operator serves only the first", name, len(i.Hosts)))
		}
		if !maps.Equal(i.Annotations, kpi.Annotations) || i.ClassName != kpi.ClassName {
			b.warn(fmt.Sprintf("%s.ingress has a different class or annotations from kpi.ingress; "+
				"the operator uses kpi.ingress's for all three hosts", name))
		}
		for _, t := range i.TLS {
			tls[t.SecretName] = true
		}
	}
	if len(kpi.TLS) > 0 {
		ing.TLSSecretName = kpi.TLS[0].SecretName
	}
	if len(tls) > 1 {
		b.warn(fmt.Sprintf("the ingresses use %d TLS Secrets; the operator uses one for all three hosts (%s). "+
			"Use a certificate that covers every host", len(tls), ing.TLSSecretName))
	}
	n.Ingress = ing
	return nil
}

// components carries scaling as the chart computes it, since the chart's defaults (autoscaled
// workers) differ from the operator's. Resources are carried only when the user set them: the
// operator's defaults are the chart's.
func (b *builder) components() error {
	c := &b.kt.Spec.Components
	kpi, worker := &b.v.KPI, &b.v.KPI.Worker
	c.KPI = b.scalable(kpi.scalableValues, "kpi", true)
	c.Enketo = b.scalable(b.v.Enketo.scalableValues, "enketo", true)
	c.Workers.Main = b.scalable(*worker, "kpi.worker", false)
	c.Workers.Kobocat = b.scalable(*worker, "kpi.worker", false)
	c.Workers.LowPriority = b.scalable(kpi.WorkerLowPrio, "kpi.workerLowPriority", false)
	c.Workers.LongRunning = kobov1alpha1.ScalableComponent{
		Component: b.component(kpi.WorkerLongRun, "kpi.workerLongRunning"),
		Replicas:  new(int32(1)),
	}
	// The chart schedules beat with kpi's node selector and the workers' affinity and tolerations.
	c.Beat = b.component(componentValues{
		Resources:    kpi.Beat.Resources,
		NodeSelector: kpi.NodeSelector,
		Tolerations:  worker.Tolerations,
		Affinity:     worker.Affinity,
	}, "kpi.beat")
	if b.v.Flower.Enabled {
		c.Flower = kobov1alpha1.FlowerComponent{Enabled: true, Component: b.component(b.v.Flower.componentValues, "flower")}
	}
	return nil
}

func (b *builder) scalable(s scalableValues, path string, budget bool) kobov1alpha1.ScalableComponent {
	out := kobov1alpha1.ScalableComponent{Component: b.component(s.componentValues, path)}
	a := s.Autoscaling
	replicas := ptr.Deref(s.ReplicaCount, 1)
	if a.Enabled {
		out.Autoscaling = &kobov1alpha1.AutoscalingSpec{
			MinReplicas: a.MinReplicas, MaxReplicas: a.MaxReplicas, TargetCPU: a.TargetCPU, TargetMemory: a.TargetMemory,
		}
	} else {
		out.Replicas = new(replicas)
	}
	// The chart only creates a budget when more than one pod can run.
	if budget && s.Budget != nil && s.Budget.MinAvailable != nil && (replicas > 1 || (a.Enabled && a.MinReplicas > 1)) {
		out.PodDisruptionBudget = &kobov1alpha1.PodDisruptionBudgetSpec{MinAvailable: *s.Budget.MinAvailable}
	}
	return out
}

func (b *builder) component(c componentValues, path string) kobov1alpha1.Component {
	out := kobov1alpha1.Component{NodeSelector: c.NodeSelector, Tolerations: c.Tolerations, Affinity: c.Affinity}
	if _, set := lookup(b.rel.Config, append(strings.Split(path, "."), "resources")...); set {
		out.Resources = c.Resources
	}
	if out.Affinity != nil && reflect.ValueOf(*out.Affinity).IsZero() {
		out.Affinity = nil
	}
	return out
}

// kpiDerived are the KPI variables the operator sets itself; an imported copy would override
// them. The obsolete ones are read by nothing in current KPI or Celery.
var kpiDerived = []string{
	"KOBOFORM_URL", "KOBOCAT_URL", "ENKETO_URL", "KOBOFORM_INTERNAL_URL", "KOBOCAT_INTERNAL_URL",
	"ENKETO_INTERNAL_URL", "ENKETO_VERSION", "PUBLIC_REQUEST_SCHEME", "KOBOCAT_PUBLIC_SUBDOMAIN",
	"PUBLIC_DOMAIN_NAME", "DJANGO_SECRET_KEY", "ENKETO_API_KEY", "ENKETO_API_TOKEN", "MONGO_DB_URL",
	envDatabaseURL, envKCDatabaseURL, envEnketoRedis, envSessionURL, envBrokerURL,
	envCacheURL, "SERVICE_ACCOUNT_BACKEND_URL", "CELERY_WORKER_AUTOSCALE", "CELERY_WORKER_MAX_TASKS_PER_CHILD",
}

var enketoDerived = []string{
	"ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY", envEnketoRedis, "ENKETO_REDIS_CACHE_URL",
}

// extraEnv keeps every other variable the release sets, in a ConfigMap and a Secret that the
// pods load after the operator's own.
func (b *builder) extraEnv() error {
	drop := slices.Concat(kpiDerived, storageKeys)
	kpiConfig := without(stringMap(b.v.KPI.Env.Normal), drop)
	kpiSecret := without(b.live.KPISecret, drop)
	kpiFrom := b.envSources(b.name+"-imported-kpi-env", kpiConfig, kpiSecret)

	enketoConfig := map[string]string{}
	for k, v := range stringMap(b.v.Enketo.Env.Normal) {
		if d, ok := kobo.EnketoDefault(k); !ok || d != v {
			enketoConfig[k] = v
		}
	}
	enketoConfig = without(enketoConfig, enketoDerived)
	enketoFrom := b.envSources(b.name+"-imported-enketo-env", enketoConfig, without(b.live.EnketoSecret, enketoDerived))

	c := &b.kt.Spec.Components
	for _, comp := range []*kobov1alpha1.Component{
		&c.KPI.Component, &c.Workers.Main.Component, &c.Workers.LowPriority.Component,
		&c.Workers.Kobocat.Component, &c.Workers.LongRunning.Component, &c.Beat, &c.Flower.Component,
	} {
		comp.EnvFrom = kpiFrom
	}
	if !c.Flower.Enabled {
		c.Flower.EnvFrom = nil
	}
	c.Enketo.EnvFrom = enketoFrom
	return nil
}

func (b *builder) envSources(name string, config, secret map[string]string) []corev1.EnvFromSource {
	var out []corev1.EnvFromSource
	ref := corev1.LocalObjectReference{Name: name}
	if len(config) > 0 {
		b.plan.ConfigMaps = append(b.plan.ConfigMaps, &corev1.ConfigMap{
			TypeMeta: metaConfigMap, ObjectMeta: b.meta(name), Data: config,
		})
		out = append(out, corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: ref}})
	}
	if len(secret) > 0 {
		b.addSecret(name, secret)
		out = append(out, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: ref}})
	}
	return out
}

func without(m map[string]string, drop []string) map[string]string {
	out := maps.Clone(m)
	for _, k := range drop {
		delete(out, k)
	}
	return out
}
