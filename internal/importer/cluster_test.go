package importer

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestGatherBuildApply(t *testing.T) {
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(fixture(t, "release-a.json")...).Build()

	rel, live, err := Gather(ctx, c, "kobo-a", testRelease)
	if err != nil {
		t.Fatal(err)
	}
	if live.MediaClaim == nil || live.MediaClaim.Name != "kobo-media-old" || live.KPISecret["DJANGO_SECRET_KEY"] == "" {
		t.Fatalf("live = %+v", live)
	}
	plan, err := Build(testRelease, "kobo-a", rel, live)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, c, plan); err != nil {
		t.Fatal(err)
	}
	keys := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "kobo-a", Name: "kobo-keys"}, keys); err != nil {
		t.Fatal(err)
	}
	if string(keys.Data["DJANGO_SECRET_KEY"]) != "a-django-secret-from-the-chart" || len(keys.OwnerReferences) != 0 {
		t.Errorf("kobo-keys = %v, owners %v", keys.Data, keys.OwnerReferences)
	}

	if err := Apply(ctx, c, plan); err != nil {
		t.Errorf("a second run failed: %v", err)
	}

	keys.Data["ENKETO_API_KEY"] = []byte("changed since")
	if err := c.Update(ctx, keys); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, c, plan); err == nil || !strings.Contains(err.Error(), "kobo-keys already exists") {
		t.Errorf("err = %v, want a refusal to overwrite kobo-keys", err)
	}
}

func TestGatherReadsExistingSecrets(t *testing.T) {
	ctx := context.Background()
	rel := releaseSecret(t, prod, 4, statusDeployed, map[string]any{
		kpiKey:   map[string]any{"existingSecret": "my-kpi"},
		"enketo": map[string]any{"existingSecret": "my-enketo"},
	})
	secret := func(name, key string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace}, Data: map[string][]byte{key: []byte(name)}}
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		&rel, secret("my-kpi", "DJANGO_SECRET_KEY"), secret("my-enketo", "ENKETO_REDIS_MAIN_URL"),
	).Build()
	_, live, err := Gather(ctx, c, testNamespace, prod)
	if err != nil {
		t.Fatal(err)
	}
	if live.KPISecret["DJANGO_SECRET_KEY"] != "my-kpi" || live.EnketoSecret["ENKETO_REDIS_MAIN_URL"] != "my-enketo" {
		t.Errorf("live = %+v", live)
	}
}

func TestGatherRefusesTwoClaims(t *testing.T) {
	vol := func(name string) map[string]any {
		return map[string]any{"name": name, "persistentVolumeClaim": map[string]any{"claimName": name}} //nolint:goconst
	}
	rel := releaseSecret(t, testRelease, 1, statusDeployed, map[string]any{
		kpiKey: map[string]any{"extraVolumes": []any{vol("kpi-media"), vol("kc-media")}},
	})
	objs := make([]client.Object, 0, 3)
	objs = append(objs, &rel)
	for _, n := range []string{"kobo-kpi", "kobo-enketo"} {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: testNamespace}})
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	if _, _, err := Gather(context.Background(), c, testNamespace, testRelease); err == nil || !strings.Contains(err.Error(), "2 claims") {
		t.Errorf("err = %v, want a refusal of two media claims", err)
	}
}
