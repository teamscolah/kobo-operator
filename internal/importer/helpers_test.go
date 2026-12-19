package importer

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// fixture loads objects captured from a real install of kobo-helm-chart 8.1.2.
func fixture(t *testing.T, name string) []client.Object {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	decoder := clientgoscheme.Codecs.UniversalDeserializer()
	out := make([]client.Object, 0, len(list.Items))
	for _, item := range list.Items {
		obj, _, err := decoder.Decode(item, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, obj.(client.Object))
	}
	return out
}

// fixtureInputs splits a fixture into the release and the live objects Gather would read.
func fixtureInputs(t *testing.T, name string) (*Release, Live) {
	t.Helper()
	var secrets []corev1.Secret
	live := Live{}
	for _, o := range fixture(t, name) {
		switch obj := o.(type) {
		case *corev1.Secret:
			switch obj.Name {
			case "kobo-kpi":
				live.KPISecret = stringData(obj.Data)
			case "kobo-enketo":
				live.EnketoSecret = stringData(obj.Data)
			default:
				secrets = append(secrets, *obj)
			}
		case *corev1.PersistentVolumeClaim:
			live.MediaClaim = obj
		}
	}
	rel, err := LatestDeployed(testRelease, secrets)
	if err != nil {
		t.Fatal(err)
	}
	return rel, live
}

func stringData(m map[string][]byte) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

// releaseSecret stores a release the way Helm 3 does.
const (
	testRelease   = "kobo"
	testNamespace = "kobo"
)

func releaseSecret(t *testing.T, name string, revision int, status string, config map[string]any) corev1.Secret {
	t.Helper()
	return chartReleaseSecret(t, chartName, name, revision, status, config)
}

func chartReleaseSecret(t *testing.T, chart, name string, revision int, status string, config map[string]any) corev1.Secret {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"name": name, "namespace": testNamespace, "version": revision, //nolint:goconst
		"info":   map[string]any{"status": status},
		"chart":  map[string]any{"metadata": map[string]any{"name": chart, "version": "8.1.2"}, "values": map[string]any{}},
		"config": config,
	})
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(body)
	_ = zw.Close()
	return corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sh.helm.release.v1." + name + ".v" + strconv.Itoa(revision), Namespace: testNamespace,
			Labels: map[string]string{"owner": "helm", "name": name, "status": status, "version": strconv.Itoa(revision)},
		},
		Type: releaseSecretType,
		Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(gz.Bytes()))},
	}
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}
