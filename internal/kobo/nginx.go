package kobo

import (
	"bytes"
	_ "embed"
	"net/url"
	"strings"
	"text/template"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

const (
	NginxPort  = 8080
	UWSGIPort  = 8000
	EnketoPort = 8005
	FlowerPort = 5555

	// RequestTimeout is uWSGI's harakiri and nginx's proxy timeout, in seconds.
	RequestTimeout = 120
	hstsMaxAge     = 15780000

	// KobocatMediaRoot is KPI's default KOBOCAT_MEDIA_ROOT; nginx serves /protected/ from it.
	KobocatMediaRoot = "/srv/src/kobocat/media"
	KPIMediaRoot     = "/srv/src/kpi/media"

	NginxTemplateKey = "default.conf.template"
	UWSGIScriptKey   = "run-uwsgi.sh"
)

var (
	//go:embed files/nginx.conf.tmpl
	nginxTemplateText string
	nginxTemplate     = template.Must(template.New("nginx").Parse(nginxTemplateText))

	//go:embed files/run-uwsgi.sh
	uwsgiScript string
)

type nginxValues struct {
	Port, BackendPort, Timeout, HSTSMaxAge int
	DomainRouting, OpenRosaOnKobocatOnly   bool
	KPIHost, KPIHostname, KobocatHostname  string
	TrustedProxyCIDRs                      []string
	ProtectedMediaPath                     string
}

func NginxConf(kt *kobov1alpha1.KoboToolbox) (string, error) {
	kpi, err := url.Parse(string(kt.Spec.Hosts.KPI))
	if err != nil {
		return "", err
	}
	kobocat, err := url.Parse(string(kt.Spec.Hosts.Kobocat))
	if err != nil {
		return "", err
	}
	v := nginxValues{
		Port:                  NginxPort,
		BackendPort:           UWSGIPort,
		Timeout:               RequestTimeout,
		HSTSMaxAge:            hstsMaxAge,
		KPIHost:               strings.ToLower(kpi.Host),
		KPIHostname:           strings.ToLower(kpi.Hostname()),
		KobocatHostname:       strings.ToLower(kobocat.Hostname()),
		OpenRosaOnKobocatOnly: kt.Spec.Networking.OpenRosaOnKobocatOnly == nil || *kt.Spec.Networking.OpenRosaOnKobocatOnly,
		TrustedProxyCIDRs:     kt.Spec.Networking.TrustedProxyCIDRs,
	}
	v.DomainRouting = v.KPIHostname != v.KobocatHostname
	if kt.Spec.Storage.Filesystem != nil {
		v.ProtectedMediaPath = KobocatMediaRoot
	}
	var b bytes.Buffer
	if err := nginxTemplate.Execute(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}

// KPIFiles is the ConfigMap data mounted into the KPI web pod.
func KPIFiles(kt *kobov1alpha1.KoboToolbox) (map[string]string, error) {
	conf, err := NginxConf(kt)
	if err != nil {
		return nil, err
	}
	return map[string]string{NginxTemplateKey: conf, UWSGIScriptKey: uwsgiScript}, nil
}
