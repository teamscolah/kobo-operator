package importer

import (
	"fmt"
	"reflect"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	whyServices    = "Services are ClusterIP on port 80"
	whyProbes      = "worker probes are fixed"
	whyAnnotations = "pod annotations are not supported"
)

var metaConfigMap = metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}

// unsupported are chart settings with no KoboToolbox field. Setting one to anything but the
// chart's default gets a warning.
var unsupported = []struct{ path, why string }{
	{"kpi.image.repository", "the operator runs kobotoolbox/kpi"},
	{"enketo.image.repository", "the operator runs kobotoolbox/enketo-express-extra-widgets"},
	{"global.timeout", "the operator's request timeout is 120 s"},
	{"kpi.beat.scheduler", "the operator picks the scheduler from the KPI version"},
	{"kpi.nginx.config", "the operator renders its own nginx.conf"},
	{"kpi.nginx.large_headers", "the operator's nginx.conf has no large-header options"},
	{"kpi.nginx.hsts_max_age", "the operator's HSTS max-age is 6 months"},
	{"kpi.nginx.domainRouting", "the operator routes by domain whenever the KPI and KoboCAT hosts differ"},
	{"nginx", "the operator's nginx sidecar is nginx:1.31 on port 8080"},
	{"kpi.containerLifecycle", "lifecycle hooks are not supported"},
	{"kpi.metrics", "kpi-metrics only works for KoboToolbox's own instances"},
	{"kpi.strategy", "rollout strategies are fixed"},
	{"enketo.strategy", "rollout strategies are fixed"},
	{"postInstall", "post-install commands are not supported"},
	{"migrationJob", "set spec.migration instead; migrations always run before a new version rolls out"},
	{"kpi.service", whyServices},
	{"enketo.service", whyServices},
	{"flower.service", whyServices},
	{"flower.args", "Flower runs with its default arguments"},
	{"kpi.worker.livenessProbe", whyProbes},
	{"kpi.workerLowPriority.livenessProbe", whyProbes},
	{"kpi.workerLongRunning.livenessProbe", whyProbes},
	{"kpi.workerLongRunning.celeryAutoscale", "the long-running pool uses Celery's defaults"},
	{"podAnnotations", whyAnnotations},
	{"kpi.podAnnotations", whyAnnotations},
	{"flower.podAnnotations", whyAnnotations},
	{"podSecurityContext", "pods run with fsGroup 1000"},
	{"securityContext", "containers run as the image's user"},
	{"serviceAccount", "pods use the namespace's default service account, without a token"},
	{"enketo.extraVolumes", "extra volumes are not supported"},
	{"enketo.extraVolumeMounts", "extra volumes are not supported"},
}

func (b *builder) warnUnsupported() {
	for _, u := range unsupported {
		path := strings.Split(u.path, ".")
		set, ok := lookup(b.rel.Config, path...)
		if !ok {
			continue
		}
		if def, ok := lookup(b.rel.Defaults, path...); ok && reflect.DeepEqual(set, def) {
			continue
		}
		b.warn(fmt.Sprintf("%s is not carried over: %s", u.path, u.why))
	}
	b.warnExtraVolumes()
}

func (b *builder) warnExtraVolumes() {
	for _, v := range b.v.KPI.ExtraVolumes {
		if b.live.MediaClaim != nil && isClaim(v, b.live.MediaClaim.Name) {
			continue
		}
		b.warn(fmt.Sprintf("kpi.extraVolumes %q is not carried over: extra volumes are not supported", v.Name))
	}
}

func isClaim(v corev1.Volume, name string) bool {
	return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == name
}
