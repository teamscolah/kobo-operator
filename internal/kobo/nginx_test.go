package kobo

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func TestNginxConfGolden(t *testing.T) {
	off := false
	cases := map[string]func(kt *kobov1alpha1.KoboToolbox){
		"filesystem": func(*kobov1alpha1.KoboToolbox) {},
		"s3": func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Storage = kobov1alpha1.StorageSpec{S3: &kobov1alpha1.S3Storage{Bucket: testBucket}}
		},
		"same-host": func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Hosts.Kobocat = kt.Spec.Hosts.KPI
		},
		"openrosa-everywhere": func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Networking.OpenRosaOnKobocatOnly = &off
		},
		"trusted-proxies-and-port": func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Hosts.KPI = "http://KF.example.org:8443"
			kt.Spec.Networking.TrustedProxyCIDRs = []string{"10.0.0.0/8", "fd00::/8"}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			kt := sampleKobo()
			mutate(kt)
			got, err := NginxConf(kt)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "nginx", name+".conf")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/kobo -update)", err)
			}
			if got != string(want) {
				t.Errorf("%s differs from the golden file; rerun with -update and review the diff", path)
			}
		})
	}
}

// Only NGINX_LOCAL_RESOLVERS may look like a shell variable in braces: the image's envsubst is
// filtered to it, and any other ${...} would be left for nginx to reject.
func TestNginxConfOnlySubstitutesResolvers(t *testing.T) {
	kt := sampleKobo()
	kt.Spec.Storage = kobov1alpha1.StorageSpec{S3: &kobov1alpha1.S3Storage{Bucket: testBucket}}
	got, err := NginxConf(kt)
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.ReplaceAll(got, "${NGINX_LOCAL_RESOLVERS}", "")
	if strings.Contains(rest, "${") {
		t.Errorf("unexpected ${...} in nginx config")
	}
	if strings.Contains(got, "8.8.8.8") {
		t.Errorf("nginx config hard-codes a public resolver")
	}
}
