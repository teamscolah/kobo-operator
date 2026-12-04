package controller

import (
	"context"
	"fmt"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

const (
	testNamespace = "default"
	testPGUser    = "kobo"
	testURLKey    = "url"
)

var nameSeq atomic.Int32

func uniqueName() string {
	return fmt.Sprintf("kobo-%d", nameSeq.Add(1))
}

func createSecret(ctx context.Context, name string, data map[string]string) {
	Expect(k8sClient.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		StringData: data,
	})).To(Succeed())
}

// newKobo creates the database Secrets it references, but not the KoboToolbox itself.
func newKobo(ctx context.Context, name string) *kobov1alpha1.KoboToolbox {
	createSecret(ctx, name+"-pg", map[string]string{keyUsername: testPGUser, keyPassword: "p@ss"})
	createSecret(ctx, name+"-mongo", map[string]string{testURLKey: "mongodb://u:p@mongo:27017/formhub"})
	createSecret(ctx, name+"-redis", map[string]string{testURLKey: "redis://:r@redis:6379"})
	return &kobov1alpha1.KoboToolbox{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: kobov1alpha1.KoboToolboxSpec{
			Version: kobov1alpha1.VersionSpec{KPI: "2.026.07g", Enketo: "7.5.1"},
			Hosts: kobov1alpha1.HostsSpec{
				KPI: "https://kf.example.org", Kobocat: "https://kc.example.org", Enketo: "https://ee.example.org",
			},
			Databases: kobov1alpha1.DatabasesSpec{
				Postgres: kobov1alpha1.PostgresSpec{
					Host:                 "pg.internal",
					CredentialsSecretRef: &kobov1alpha1.LocalSecretRef{Name: name + "-pg"},
				},
				Mongo: kobov1alpha1.URLSource{URLSecretRef: kobov1alpha1.SecretKeyRef{Name: name + "-mongo", Key: testURLKey}},
				Redis: kobov1alpha1.URLSource{URLSecretRef: kobov1alpha1.SecretKeyRef{Name: name + "-redis", Key: testURLKey}},
			},
			Storage: kobov1alpha1.StorageSpec{
				Filesystem: &kobov1alpha1.FilesystemStorage{Size: resource.MustParse("10Gi")},
			},
		},
	}
}

func reconcileKobo(ctx context.Context, name string) {
	r := &KoboToolboxReconciler{
		Client: k8sClient, Scheme: k8sClient.Scheme(),
		Reach: func(ctx context.Context, ep kobo.Endpoint) error { return reachDatabase(ctx, ep) },
	}
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: testNamespace}})
	Expect(err).NotTo(HaveOccurred())
}

func getSecret(ctx context.Context, name string) *corev1.Secret {
	s := &corev1.Secret{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, s)).To(Succeed())
	return s
}

func getConfigMap(ctx context.Context, name string) *corev1.ConfigMap {
	cm := &corev1.ConfigMap{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, cm)).To(Succeed())
	return cm
}

func condition(ctx context.Context, name, condType string) *metav1.Condition {
	kt := &kobov1alpha1.KoboToolbox{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, kt)).To(Succeed())
	return meta.FindStatusCondition(kt.Status.Conditions, condType)
}

func ownedBy(obj client.Object, name string) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "KoboToolbox" && ref.Name == name && ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}

var _ = Describe("KoboToolbox Controller", func() {
	ctx := context.Background()

	It("writes the keys, the env Secrets and ConfigMaps, and reports both conditions", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)

		keys := getSecret(ctx, name+"-keys")
		Expect(keys.Data["DJANGO_SECRET_KEY"]).To(HaveLen(64))
		Expect(keys.Data["ENKETO_API_KEY"]).To(HaveLen(64))
		Expect(keys.OwnerReferences).To(BeEmpty(), "deleting the KoboToolbox must not delete its keys")

		kpi := getSecret(ctx, name+"-kpi-env")
		Expect(ownedBy(kpi, name)).To(BeTrue())
		Expect(string(kpi.Data["DATABASE_URL"])).To(Equal("postgis://kobo:p%40ss@pg.internal:5432/koboform"))
		Expect(string(kpi.Data["KC_DATABASE_URL"])).To(Equal("postgis://kobo:p%40ss@pg.internal:5432/kobocat"))
		Expect(string(kpi.Data["CELERY_BROKER_URL"])).To(Equal("redis://:r@redis:6379/2"))
		Expect(kpi.Data["DJANGO_SECRET_KEY"]).To(Equal(keys.Data["DJANGO_SECRET_KEY"]))

		enketo := getSecret(ctx, name+"-enketo-env")
		Expect(ownedBy(enketo, name)).To(BeTrue())
		Expect(enketo.Data["ENKETO_LINKED_FORM_AND_DATA_SERVER_API_KEY"]).To(Equal(keys.Data["ENKETO_API_KEY"]))

		kpiConfig := getConfigMap(ctx, name+"-kpi-env")
		Expect(ownedBy(kpiConfig, name)).To(BeTrue())
		Expect(kpiConfig.Data["KOBOFORM_INTERNAL_URL"]).To(Equal("http://" + name + "-kpi"))
		Expect(kpiConfig.Data).NotTo(HaveKey("DATABASE_URL"))
		Expect(getConfigMap(ctx, name+"-enketo-env").Data["ENKETO_CSP_ENABLED"]).To(Equal("true"))

		Expect(condition(ctx, name, kobov1alpha1.ConditionConfigValid).Status).To(Equal(metav1.ConditionTrue))
		Expect(condition(ctx, name, kobov1alpha1.ConditionSecretsReady).Status).To(Equal(metav1.ConditionTrue))
	})

	It("never regenerates the keys", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		first := getSecret(ctx, name+"-keys").Data

		Expect(k8sClient.Delete(ctx, getSecret(ctx, name+"-kpi-env"))).To(Succeed())
		reconcileKobo(ctx, name)
		reconcileKobo(ctx, name)

		Expect(getSecret(ctx, name+"-keys").Data).To(Equal(first))
		Expect(getSecret(ctx, name+"-kpi-env").Data["DJANGO_SECRET_KEY"]).To(Equal(first["DJANGO_SECRET_KEY"]))
	})

	It("adopts an existing keys Secret, as after an import or a re-created KoboToolbox", func() {
		name := uniqueName()
		createSecret(ctx, name+"-keys", map[string]string{"DJANGO_SECRET_KEY": "kept-django", "ENKETO_API_KEY": "kept-enketo"})
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)

		kpi := getSecret(ctx, name+"-kpi-env")
		Expect(string(kpi.Data["DJANGO_SECRET_KEY"])).To(Equal("kept-django"))
		Expect(string(kpi.Data["ENKETO_API_KEY"])).To(Equal("kept-enketo"))
	})

	It("uses secretsRef instead of generating keys", func() {
		name := uniqueName()
		createSecret(ctx, name+"-mine", map[string]string{"DJANGO_SECRET_KEY": "my-django", "ENKETO_API_KEY": "my-enketo"})
		kt := newKobo(ctx, name)
		kt.Spec.SecretsRef = &kobov1alpha1.LocalSecretRef{Name: name + "-mine"}
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)

		Expect(string(getSecret(ctx, name+"-kpi-env").Data["DJANGO_SECRET_KEY"])).To(Equal("my-django"))
		err := k8sClient.Get(ctx, types.NamespacedName{Name: name + "-keys", Namespace: testNamespace}, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "no keys Secret should be generated with secretsRef")
	})

	It("reports a missing Secret, then recovers once it exists", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		kt.Spec.Databases.Postgres.CredentialsSecretRef = &kobov1alpha1.LocalSecretRef{Name: name + "-absent"}
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)

		cond := condition(ctx, name, kobov1alpha1.ConditionConfigValid)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(ReasonMissingSecret))
		Expect(cond.Message).To(ContainSubstring(name + "-absent"))

		createSecret(ctx, name+"-absent", map[string]string{keyUsername: testPGUser, keyPassword: "x"})
		reconcileKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionConfigValid).Status).To(Equal(metav1.ConditionTrue))
	})

	It("reports a missing key", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		createSecret(ctx, name+"-pg-nopass", map[string]string{keyUsername: testPGUser})
		kt.Spec.Databases.Postgres.CredentialsSecretRef = &kobov1alpha1.LocalSecretRef{Name: name + "-pg-nopass"}
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)

		cond := condition(ctx, name, kobov1alpha1.ConditionConfigValid)
		Expect(cond.Reason).To(Equal(ReasonMissingSecret))
		Expect(cond.Message).To(ContainSubstring("password"))
	})

	It("reports a value it cannot use", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		createSecret(ctx, name+"-redis-db", map[string]string{testURLKey: "redis://redis:6379/3"})
		kt.Spec.Databases.Redis.URLSecretRef.Name = name + "-redis-db"
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)

		cond := condition(ctx, name, kobov1alpha1.ConditionConfigValid)
		Expect(cond.Reason).To(Equal(ReasonInvalidConfig))
		Expect(cond.Message).To(ContainSubstring("redis"))
	})

	It("refuses to overwrite a Secret it does not own", func() {
		name := uniqueName()
		createSecret(ctx, name+"-kpi-env", map[string]string{"SOMEONE": "else"})
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)

		Expect(getSecret(ctx, name+"-kpi-env").Data).To(Equal(map[string][]byte{"SOMEONE": []byte("else")}))
		cond := condition(ctx, name, kobov1alpha1.ConditionSecretsReady)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(ReasonNameConflict))
	})

	It("maps a referenced Secret to the KoboToolboxes that read it", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		r := &KoboToolboxReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Reach: func(ctx context.Context, ep kobo.Endpoint) error { return reachDatabase(ctx, ep) },
		}

		requests := r.requestsForSecret(ctx, getSecret(ctx, name+"-redis"))
		Expect(requests).To(ConsistOf(reconcile.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: testNamespace}}))

		createSecret(ctx, name+"-unrelated", map[string]string{"a": "b"})
		Expect(r.requestsForSecret(ctx, getSecret(ctx, name+"-unrelated"))).To(BeEmpty())
	})
})

var _ = Describe("KoboToolbox API validation", func() {
	ctx := context.Background()

	expectRejected := func(mutate func(*kobov1alpha1.KoboToolbox), message string) {
		kt := newKobo(ctx, uniqueName())
		mutate(kt)
		err := k8sClient.Create(ctx, kt)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(message))
	}

	It("requires both versions", func() {
		expectRejected(func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.Version.KPI = "" }, "spec.version.kpi")
	})

	It("rejects URLs that are not http(s) or carry a path", func() {
		for _, bad := range []kobov1alpha1.PublicURL{"ftp://kf.example.org", "https://kf.example.org/kobo", "kf.example.org", "https://kf.example.org?x=1"} {
			expectRejected(func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.Hosts.KPI = bad }, "must be an http(s) URL")
		}
	})

	It("accepts a trailing slash and a port", func() {
		kt := newKobo(ctx, uniqueName())
		kt.Spec.Hosts.KPI = "https://kf.example.org:8443/"
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
	})

	It("needs exactly one of s3 or filesystem", func() {
		expectRejected(func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Storage.S3 = &kobov1alpha1.S3Storage{Bucket: "media"}
		}, "set exactly one of s3 or filesystem")
		expectRejected(func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Storage.Filesystem = nil
		}, "set exactly one of s3 or filesystem")
	})

	It("needs exactly one of postgres host or urlSecretRef, and credentials with a host", func() {
		expectRejected(func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Databases.Postgres.URLSecretRef = &kobov1alpha1.LocalSecretRef{Name: "urls"}
		}, "set exactly one of host or urlSecretRef")
		expectRejected(func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Databases.Postgres.CredentialsSecretRef = nil
		}, "credentialsSecretRef is required with host")
	})

	It("defaults the postgres port and database names", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		kt := &kobov1alpha1.KoboToolbox{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, kt)).To(Succeed())
		Expect(kt.Spec.Databases.Postgres.Port).To(Equal(int32(5432)))
		Expect(kt.Spec.Databases.Postgres.KPIDatabase).To(Equal("koboform"))
		Expect(kt.Spec.Databases.Postgres.KobocatDatabase).To(Equal("kobocat"))
	})
})
