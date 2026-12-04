package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

var deploymentSuffixes = []string{"-kpi", "-worker-main", "-worker-low-priority", "-worker-kobocat",
	"-worker-long-running", "-beat", "-enketo"}

func get(ctx context.Context, name string, obj client.Object) error {
	return k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, obj)
}

func getDeployment(ctx context.Context, name string) *appsv1.Deployment {
	d := &appsv1.Deployment{}
	Expect(get(ctx, name, d)).To(Succeed())
	return d
}

func configHash(ctx context.Context, name string) string {
	return getDeployment(ctx, name).Spec.Template.Annotations[kobo.ConfigHashAnnotation]
}

func updateKobo(ctx context.Context, name string, mutate func(*kobov1alpha1.KoboToolbox)) {
	kt := &kobov1alpha1.KoboToolbox{}
	Expect(get(ctx, name, kt)).To(Succeed())
	mutate(kt)
	Expect(k8sClient.Update(ctx, kt)).To(Succeed())
	reconcileKobo(ctx, name)
}

func expectGone(ctx context.Context, name string, obj client.Object) {
	ExpectWithOffset(1, apierrors.IsNotFound(get(ctx, name, obj))).To(BeTrue(), "%T %s still exists", obj, name)
}

// markAvailable plays the Deployment controller, which envtest does not run.
func markAvailable(ctx context.Context, name string) {
	d := getDeployment(ctx, name)
	d.Status = appsv1.DeploymentStatus{
		ObservedGeneration: d.Generation,
		Replicas:           1, UpdatedReplicas: 1, AvailableReplicas: 1, ReadyReplicas: 1,
		Conditions: []appsv1.DeploymentCondition{{
			Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue,
			LastUpdateTime: metav1.Now(), LastTransitionTime: metav1.Now(), Reason: "MinimumReplicasAvailable",
		}},
	}
	Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
}

var _ = Describe("KoboToolbox workloads", func() {
	ctx := context.Background()

	It("creates every Deployment, the Services and the media claim, and waits for them", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)

		for _, suffix := range deploymentSuffixes {
			d := getDeployment(ctx, name+suffix)
			Expect(ownedBy(d, name)).To(BeTrue(), d.Name)
			Expect(d.Spec.Template.Annotations[kobo.ConfigHashAnnotation]).NotTo(BeEmpty(), d.Name)
		}
		Expect(getDeployment(ctx, name+"-beat").Spec.Strategy.Type).To(Equal(appsv1.RecreateDeploymentStrategyType))
		expectGone(ctx, name+"-flower", &appsv1.Deployment{})

		svc := &corev1.Service{}
		Expect(get(ctx, name+"-kpi", svc)).To(Succeed())
		Expect(svc.Spec.Selector).To(HaveKeyWithValue(kobo.LabelComponent, "kpi"))
		Expect(get(ctx, name+"-enketo", &corev1.Service{})).To(Succeed())

		files := getConfigMap(ctx, name+"-kpi-files")
		Expect(files.Data).To(HaveKey(kobo.NginxTemplateKey))
		Expect(files.Data).To(HaveKey(kobo.UWSGIScriptKey))

		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(claim.OwnerReferences).To(BeEmpty(), "deleting the KoboToolbox must not delete media")
		Expect(claim.Spec.AccessModes).To(ConsistOf(corev1.ReadWriteMany))

		Expect(condition(ctx, name, kobov1alpha1.ConditionAvailable).Reason).To(Equal(ReasonProgressing))
		for _, suffix := range deploymentSuffixes {
			markAvailable(ctx, name+suffix)
		}
		reconcileKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionAvailable).Status).To(Equal(metav1.ConditionTrue))
	})

	It("rolls only the pods whose environment changed", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)
		kpi, worker, enketo := configHash(ctx, name+"-kpi"), configHash(ctx, name+"-worker-main"), configHash(ctx, name+"-enketo")

		reconcileKobo(ctx, name)
		Expect(configHash(ctx, name+"-kpi")).To(Equal(kpi), "a no-op reconcile must not roll pods")

		mongo := getSecret(ctx, name+"-mongo")
		mongo.Data[testURLKey] = []byte("mongodb://u:rotated@mongo:27017/formhub")
		Expect(k8sClient.Update(ctx, mongo)).To(Succeed())
		reconcileKobo(ctx, name)

		Expect(configHash(ctx, name+"-kpi")).NotTo(Equal(kpi))
		Expect(configHash(ctx, name+"-worker-main")).NotTo(Equal(worker))
		Expect(configHash(ctx, name+"-enketo")).To(Equal(enketo), "Enketo does not read the Mongo URL")
	})

	It("rolls the KPI web pods, and only those, when the nginx config changes", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)
		web, worker := configHash(ctx, name+"-kpi"), configHash(ctx, name+"-worker-main")

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Networking.TrustedProxyCIDRs = []string{"10.0.0.0/8"}
		})
		Expect(configHash(ctx, name+"-kpi")).NotTo(Equal(web))
		Expect(configHash(ctx, name+"-worker-main")).To(Equal(worker))
	})

	It("leaves replicas to the HPA, and removes the HPA and PDB when the spec drops them", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		kt.Spec.Components.Workers.Main.Autoscaling = &kobov1alpha1.AutoscalingSpec{MinReplicas: 1, MaxReplicas: 4, TargetCPU: new(int32(80))}
		kt.Spec.Components.Workers.Main.PodDisruptionBudget = &kobov1alpha1.PodDisruptionBudgetSpec{MinAvailable: intstr.FromInt32(1)}
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)

		hpa := &autoscalingv2.HorizontalPodAutoscaler{}
		Expect(get(ctx, name+"-worker-main", hpa)).To(Succeed())
		Expect(hpa.Spec.MaxReplicas).To(BeEquivalentTo(4))
		Expect(get(ctx, name+"-worker-main", &policyv1.PodDisruptionBudget{})).To(Succeed())

		d := getDeployment(ctx, name+"-worker-main")
		d.Spec.Replicas = new(int32(3))
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		reconcileKobo(ctx, name)
		Expect(*getDeployment(ctx, name+"-worker-main").Spec.Replicas).To(BeEquivalentTo(3))

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Components.Workers.Main.Autoscaling = nil
			kt.Spec.Components.Workers.Main.PodDisruptionBudget = nil
		})
		expectGone(ctx, name+"-worker-main", &autoscalingv2.HorizontalPodAutoscaler{})
		expectGone(ctx, name+"-worker-main", &policyv1.PodDisruptionBudget{})
		Expect(*getDeployment(ctx, name+"-worker-main").Spec.Replicas).To(BeEquivalentTo(1))
	})

	It("adds and removes Flower and the Ingress with the spec", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)
		expectGone(ctx, name, &networkingv1.Ingress{})

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Components.Flower.Enabled = true
			kt.Spec.Networking.Ingress = &kobov1alpha1.IngressSpec{ClassName: new("nginx"), TLSSecretName: "kobo-tls"}
		})
		Expect(get(ctx, name+"-flower", &appsv1.Deployment{})).To(Succeed())
		Expect(get(ctx, name+"-flower", &corev1.Service{})).To(Succeed())
		ing := &networkingv1.Ingress{}
		Expect(get(ctx, name, ing)).To(Succeed())
		Expect(ing.Spec.Rules).To(HaveLen(3))
		Expect(ing.Spec.TLS[0].SecretName).To(Equal("kobo-tls"))

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Components.Flower.Enabled = false
			kt.Spec.Networking.Ingress = nil
		})
		expectGone(ctx, name+"-flower", &appsv1.Deployment{})
		expectGone(ctx, name+"-flower", &corev1.Service{})
		expectGone(ctx, name, &networkingv1.Ingress{})
	})

	It("refuses to take over a Deployment it does not own", func() {
		name := uniqueName()
		labels := map[string]string{"app": "someone-else"}
		Expect(k8sClient.Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-beat", Namespace: testNamespace},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
				},
			},
		})).To(Succeed())
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)

		cond := condition(ctx, name, kobov1alpha1.ConditionAvailable)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(ReasonNameConflict))
		Expect(getDeployment(ctx, name+"-beat").Spec.Template.Spec.Containers[0].Image).To(Equal("busybox"))
	})

	It("keeps an existing media claim", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-media", Namespace: testNamespace, Labels: map[string]string{"imported": "true"}},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resourceQuantity("1Gi")}},
			},
		})).To(Succeed())
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)

		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(claim.Labels).To(HaveKeyWithValue("imported", "true"))
		Expect(condition(ctx, name, kobov1alpha1.ConditionAvailable).Reason).To(Equal(ReasonProgressing))
	})
})

var _ = Describe("KoboToolbox components validation", func() {
	ctx := context.Background()

	It("rejects replicas together with autoscaling, and a bad CIDR", func() {
		kt := newKobo(ctx, uniqueName())
		kt.Spec.Components.KPI.Replicas = new(int32(2))
		kt.Spec.Components.KPI.Autoscaling = &kobov1alpha1.AutoscalingSpec{MinReplicas: 1, MaxReplicas: 2, TargetCPU: new(int32(80))}
		Expect(k8sClient.Create(ctx, kt)).To(MatchError(ContainSubstring("set replicas or autoscaling, not both")))

		kt = newKobo(ctx, uniqueName())
		kt.Spec.Networking.TrustedProxyCIDRs = []string{"10.0.0.1"}
		Expect(k8sClient.Create(ctx, kt)).To(MatchError(ContainSubstring("each entry must be a CIDR")))

		kt = newKobo(ctx, uniqueName())
		kt.Spec.Components.Enketo.Autoscaling = &kobov1alpha1.AutoscalingSpec{MinReplicas: 3, MaxReplicas: 2}
		Expect(k8sClient.Create(ctx, kt)).To(MatchError(And(
			ContainSubstring("maxReplicas must be at least minReplicas"),
			ContainSubstring("set targetCPU, targetMemory or both"),
		)))
	})
})

func resourceQuantity(s string) resource.Quantity { return resource.MustParse(s) }
