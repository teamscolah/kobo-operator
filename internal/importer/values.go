package importer

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// chartValues is the subset of kobo-helm-chart 8.x values the import maps onto a KoboToolbox.
type chartValues struct {
	NameOverride     string `json:"nameOverride"`
	FullnameOverride string `json:"fullnameOverride"`
	Kobotoolbox      struct {
		Redis           string `json:"redis"`
		RedisParameters string `json:"redisParameters"`
	} `json:"kobotoolbox"`
	KPI struct {
		Version        string          `json:"version"`
		ExistingSecret string          `json:"existingSecret"`
		Env            envValues       `json:"env"`
		ExtraVolumes   []corev1.Volume `json:"extraVolumes"`
		Ingress        ingressValues   `json:"ingress"`
		Worker         scalableValues  `json:"worker"`
		WorkerLowPrio  scalableValues  `json:"workerLowPriority"`
		WorkerLongRun  componentValues `json:"workerLongRunning"`
		Beat           componentValues `json:"beat"`
		Nginx          struct {
			TrustedProxyCIDRs     []string `json:"trustedProxyCIDRs"`
			OpenRosaOnKobocatOnly *bool    `json:"openRosaOnKobocatOnly"`
		} `json:"nginx"`
		scalableValues `json:",inline"`
	} `json:"kpi"`
	Kobocat struct {
		Ingress ingressValues `json:"ingress"`
	} `json:"kobocat"`
	Enketo struct {
		Version        string        `json:"version"`
		ExistingSecret string        `json:"existingSecret"`
		Env            envValues     `json:"env"`
		Ingress        ingressValues `json:"ingress"`
		scalableValues `json:",inline"`
	} `json:"enketo"`
	Flower struct {
		Enabled         bool `json:"enabled"`
		componentValues `json:",inline"`
	} `json:"flower"`
	Postgresql       enabledValues                 `json:"postgresql"`
	Mongodb          enabledValues                 `json:"mongodb"`
	Redis            enabledValues                 `json:"redis"`
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets"`
}

type enabledValues struct {
	Enabled bool `json:"enabled"`
}

type envValues struct {
	Normal map[string]any `json:"normal"`
}

type componentValues struct {
	Resources    *corev1.ResourceRequirements `json:"resources"`
	NodeSelector map[string]string            `json:"nodeSelector"`
	Tolerations  []corev1.Toleration          `json:"tolerations"`
	Affinity     *corev1.Affinity             `json:"affinity"`
}

type scalableValues struct {
	componentValues `json:",inline"`
	ReplicaCount    *int32 `json:"replicaCount"`
	Autoscaling     struct {
		Enabled      bool   `json:"enabled"`
		MinReplicas  int32  `json:"minReplicas"`
		MaxReplicas  int32  `json:"maxReplicas"`
		TargetCPU    *int32 `json:"targetCPU"`
		TargetMemory *int32 `json:"targetMemory"`
	} `json:"autoscaling"`
	Budget *struct {
		MinAvailable *intstr.IntOrString `json:"minAvailable"`
	} `json:"budget"`
}

type ingressValues struct {
	Enabled     bool              `json:"enabled"`
	ClassName   string            `json:"className"`
	Annotations map[string]string `json:"annotations"`
	Hosts       []struct {
		Host string `json:"host"`
	} `json:"hosts"`
	TLS []struct {
		SecretName string `json:"secretName"`
	} `json:"tls"`
}

func parseValues(values map[string]any) (*chartValues, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	v := &chartValues{}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, fmt.Errorf("chart values: %w", err)
	}
	return v, nil
}

// fullname repeats the chart's kobo.fullname helper.
func fullname(release string, v *chartValues) string {
	if v.FullnameOverride != "" {
		return trimName(v.FullnameOverride)
	}
	name := chartName
	if v.NameOverride != "" {
		name = v.NameOverride
	}
	if strings.Contains(release, name) {
		return trimName(release)
	}
	return trimName(release + "-" + name)
}

func trimName(s string) string {
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.TrimSuffix(s, "-")
}

// envString renders a values entry the way the chart's `quote` does.
func envString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func stringMap(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = envString(v)
	}
	return out
}
