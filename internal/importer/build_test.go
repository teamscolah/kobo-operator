package importer

import (
	"flag"
	"maps"
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// planView is a Plan as the golden files show it: what is created, with which data.
type planView struct {
	KoboToolbox any                          `json:"koboToolbox"`
	Secrets     map[string]map[string]string `json:"secrets"`
	ConfigMaps  map[string]map[string]string `json:"configMaps,omitempty"`
	Warnings    []string                     `json:"warnings,omitempty"`
	Steps       []string                     `json:"steps,omitempty"`
}

func view(p *Plan) planView {
	v := planView{KoboToolbox: p.KoboToolbox, Secrets: map[string]map[string]string{}, Warnings: p.Warnings, Steps: p.Steps}
	for _, s := range p.Secrets {
		v.Secrets[s.Name] = stringData(s.Data)
	}
	for _, cm := range p.ConfigMaps {
		if v.ConfigMaps == nil {
			v.ConfigMaps = map[string]map[string]string{}
		}
		v.ConfigMaps[cm.Name] = cm.Data
	}
	return v
}

func TestBuildRealReleases(t *testing.T) {
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			rel, live := fixtureInputs(t, "release-"+name+".json")
			plan, err := Build(testRelease, "kobo-"+name, rel, live)
			if err != nil {
				t.Fatal(err)
			}
			got, err := yaml.Marshal(view(plan))
			if err != nil {
				t.Fatal(err)
			}
			golden := "testdata/release-" + name + ".golden.yaml"
			if *update {
				if err := os.WriteFile(golden, got, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("plan differs from %s (run with -update to accept):\n%s", golden, got)
			}
		})
	}
}

// TestBuildKeepsKeysAndDropsDerived pins what matters most in release A: the chart's keys are
// copied as they are, and no imported variable shadows one the operator sets.
func TestBuildKeepsKeysAndDropsDerived(t *testing.T) {
	rel, live := fixtureInputs(t, "release-a.json")
	plan, err := Build(testRelease, "kobo-a", rel, live)
	if err != nil {
		t.Fatal(err)
	}
	v := view(plan)
	if k := v.Secrets["kobo-keys"]; k["DJANGO_SECRET_KEY"] != "a-django-secret-from-the-chart" || k["ENKETO_API_KEY"] != "a-enketo-key" {
		t.Errorf("keys = %v", k)
	}
	if r := v.Secrets["kobo-redis"]["url"]; r != "redis://:pw@redis.example.internal:6379?ssl_cert_reqs=none" {
		t.Errorf("redis = %q", r)
	}
	imported := maps.Clone(v.ConfigMaps["kobo-imported-kpi-env"])
	maps.Copy(imported, v.Secrets["kobo-imported-kpi-env"])
	for _, k := range append(kpiDerived, storageKeys...) {
		if _, ok := imported[k]; ok {
			t.Errorf("imported env sets %s, which the operator derives", k)
		}
	}
	if imported["EMAIL_HOST_PASSWORD"] != "smtp-pw" || imported["EMAIL_HOST"] != "smtp.example.org" {
		t.Errorf("custom variables not carried: %v", imported)
	}
	if got := v.ConfigMaps["kobo-imported-enketo-env"]; len(got) != 1 || got["ENKETO_APP_NAME"] != "Our Enketo" {
		t.Errorf("enketo env = %v, want only the changed ENKETO_APP_NAME", got)
	}
}

func TestBuildRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(rel *Release, live *Live)
		want   string
	}{
		{"bundled postgres", func(r *Release, _ *Live) { set(r, true, "postgresql", "enabled") },
			"chart's own postgresql"},
		{"no version", func(r *Release, _ *Live) { set(r, "", kpiKey, versionKey) }, "kpi.version"},
		{"enketo key mismatch", func(_ *Release, l *Live) { l.EnketoSecret["ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY"] = "other" },
			"different Enketo API keys"},
		{"no django key", func(_ *Release, l *Live) { delete(l.KPISecret, "DJANGO_SECRET_KEY") }, "DJANGO_SECRET_KEY"},
		{"unexpanded password", func(_ *Release, l *Live) {
			l.KPISecret["DATABASE_URL"] = "postgres://postgres:$(POSTGRES_PASSWORD)@kobo-postgresql:5432/koboform"
		}, "$(...)"},
		{"two redis servers", func(_ *Release, l *Live) { l.KPISecret["CACHE_URL"] = "redis://:pw@cache.example.internal:6379/4" },
			"different Redis server"},
		{"enketo off database 0", func(_ *Release, l *Live) {
			l.EnketoSecret["ENKETO_REDIS_MAIN_URL"] = "redis://:pw@redis.example.internal:6379/3?ssl_cert_reqs=none"
		}, "Enketo's data is in database 0"},
		{"two buckets", func(r *Release, _ *Live) {
			set(r, "storages.backends.s3boto3.S3Boto3Storage", kpiKey, "env", "normal", "KPI_DEFAULT_FILE_STORAGE")
			set(r, "kpi-media", kpiKey, "env", "normal", "KPI_AWS_STORAGE_BUCKET_NAME")
			set(r, "kc-media", kpiKey, "env", "normal", "KOBOCAT_AWS_STORAGE_BUCKET_NAME")
		}, "one bucket for both"},
		{"other storage backend", func(r *Release, _ *Live) {
			set(r, "storages.backends.azure_storage.AzureStorage", kpiKey, "env", "normal", "KPI_DEFAULT_FILE_STORAGE")
		}, "AzureStorage"},
		{"no public URL", func(r *Release, _ *Live) { set(r, false, "enketo", "ingress", "enabled") }, "public Enketo URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel, live := fixtureInputs(t, "release-a.json")
			tc.change(rel, &live)
			_, err := Build(testRelease, "kobo-a", rel, live)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestBuildHostsFromDomain(t *testing.T) {
	rel, live := fixtureInputs(t, "release-a.json")
	for _, c := range []string{"kpi", "kobocat", "enketo"} {
		set(rel, false, c, "ingress", "enabled")
	}
	set(rel, "example.com", kpiKey, "env", "normal", "PUBLIC_DOMAIN_NAME")
	set(rel, "http", kpiKey, "env", "normal", "PUBLIC_REQUEST_SCHEME")
	set(rel, "kc", kpiKey, "env", "normal", "KOBOCAT_PUBLIC_SUBDOMAIN")
	plan, err := Build(testRelease, "kobo-a", rel, live)
	if err != nil {
		t.Fatal(err)
	}
	h := plan.KoboToolbox.Spec.Hosts
	if h.KPI != "http://kobo.example.com" || h.Kobocat != "http://kc.example.com" || h.Enketo != "http://ee.example.com" {
		t.Errorf("hosts = %+v", h)
	}
	if plan.KoboToolbox.Spec.Networking.Ingress != nil {
		t.Error("an Ingress was configured for a release without one")
	}
}

func TestBuildWarnsOnlyAboutChangedSettings(t *testing.T) {
	rel, live := fixtureInputs(t, "release-a.json")
	set(rel, "kobotoolbox/kpi", kpiKey, "image", "repository")
	plan, err := Build(testRelease, "kobo-a", rel, live)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range plan.Warnings {
		if strings.Contains(w, "kpi.image.repository") {
			t.Errorf("warned about a setting left at the chart default: %s", w)
		}
	}
}

// set changes a value both in what the user set and in the merged values.
func set(r *Release, value any, path ...string) {
	for _, m := range []map[string]any{r.Config, r.Values} {
		for _, p := range path[:len(path)-1] {
			next, ok := m[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[p] = next
			}
			m = next
		}
		m[path[len(path)-1]] = value
	}
}
