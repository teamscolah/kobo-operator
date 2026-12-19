package importer

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestDecodeRealRelease(t *testing.T) {
	rel, _ := fixtureInputs(t, "release-a.json")
	if rel.Name != testRelease || rel.Revision != 1 || rel.Status != statusDeployed || rel.ChartVersion != "8.1.2" {
		t.Fatalf("release = %s rev %d %s chart %s", rel.Name, rel.Revision, rel.Status, rel.ChartVersion)
	}
	if v, _ := lookup(rel.Values, kpiKey, versionKey); v != "2.026.33" {
		t.Errorf("kpi.version = %v", v)
	}
	// A default the user did not touch comes from the chart.
	if v, _ := lookup(rel.Values, kpiKey, "worker", "autoscaling", "maxReplicas"); v != float64(20) {
		t.Errorf("kpi.worker.autoscaling.maxReplicas = %v", v)
	}
	if _, ok := lookup(rel.Config, kpiKey, "worker"); ok {
		t.Error("Config holds a chart default")
	}
}

func TestCoalesce(t *testing.T) {
	defaults := map[string]any{"a": map[string]any{"x": 1, "y": 2}, "b": "keep", "c": "drop"}
	config := map[string]any{"a": map[string]any{"y": 3}, "c": nil, "d": []any{"new"}}
	got := coalesce(defaults, config)
	want := map[string]any{"a": map[string]any{"x": 1, "y": 3}, "b": "keep", "d": []any{"new"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("coalesce = %v, want %v", got, want)
	}
	if defaults["c"] != "drop" {
		t.Error("coalesce changed the defaults")
	}
}

func TestLatestDeployed(t *testing.T) {
	cfg := func(v string) map[string]any { return map[string]any{kpiKey: map[string]any{versionKey: v}} }
	secrets := []corev1.Secret{
		releaseSecret(t, testRelease, 1, "superseded", cfg("one")),
		releaseSecret(t, testRelease, 2, statusDeployed, cfg("two")),
		releaseSecret(t, testRelease, 3, "failed", cfg("three")),
		releaseSecret(t, "other", 9, statusDeployed, cfg("other")),
	}
	rel, err := LatestDeployed(testRelease, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Revision != 2 {
		t.Errorf("picked revision %d, want the deployed 2", rel.Revision)
	}

	if _, err := LatestDeployed(testRelease, secrets[2:3]); err == nil {
		t.Error("a release with no deployed revision was accepted")
	}
	other := chartReleaseSecret(t, "wordpress", testRelease, 1, statusDeployed, nil)
	if _, err := LatestDeployed(testRelease, []corev1.Secret{other}); err == nil {
		t.Error("a release of another chart was accepted")
	}
}

const (
	kpiKey     = "kpi"
	versionKey = "version"
	prod       = "prod"
	prodKobo   = "prod-kobo"
)

func TestFullname(t *testing.T) {
	for _, tc := range []struct {
		release, name, full, want string
	}{
		{testRelease, "", "", testRelease},
		{prodKobo, "", "", prodKobo},
		{prod, "", "", prodKobo},
		{prod, "kt", "", "prod-kt"},
		{prod, "", "toolbox", "toolbox"},
	} {
		v := &chartValues{NameOverride: tc.name, FullnameOverride: tc.full}
		if got := fullname(tc.release, v); got != tc.want {
			t.Errorf("fullname(%q, %q, %q) = %q, want %q", tc.release, tc.name, tc.full, got, tc.want)
		}
	}
}
