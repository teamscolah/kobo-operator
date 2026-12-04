package controller

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

var alwaysReachable = func(context.Context, kobo.Endpoint) error { return nil }

// reachDatabase stands in for the TCP check; tests swap it to make a database unreachable.
var reachDatabase = alwaysReachable

func getKobo(ctx context.Context, name string) *kobov1alpha1.KoboToolbox {
	kt := &kobov1alpha1.KoboToolbox{}
	ExpectWithOffset(1, get(ctx, name, kt)).To(Succeed())
	return kt
}

func migrationJobs(ctx context.Context, name string) []batchv1.Job {
	list := &batchv1.JobList{}
	ExpectWithOffset(1, k8sClient.List(ctx, list, client.InNamespace(testNamespace), client.MatchingLabels{
		kobo.LabelInstance: name, kobo.LabelComponent: kobo.ComponentMigration,
	})).To(Succeed())
	return list.Items
}

func migrationJob(ctx context.Context, name string) *batchv1.Job {
	jobs := migrationJobs(ctx, name)
	ExpectWithOffset(1, jobs).To(HaveLen(1))
	return &jobs[0]
}

// finishMigration plays the Job controller, which envtest does not run.
func finishMigration(ctx context.Context, job *batchv1.Job, succeeded bool) {
	now := metav1.Now()
	if job.Status.StartTime == nil {
		start := metav1.NewTime(time.Now().Add(-time.Minute))
		job.Status.StartTime = &start
	}
	job.Status.Active = 0
	if succeeded {
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &now
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, LastTransitionTime: now},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: now},
		}
	} else {
		job.Status.Failed = 3
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, LastTransitionTime: now, Reason: "BackoffLimitExceeded"},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: now, Reason: "BackoffLimitExceeded"},
		}
	}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, job)).To(Succeed())
}

// installKobo creates a KoboToolbox and takes it through its first migration to Ready.
func installKobo(ctx context.Context, kt *kobov1alpha1.KoboToolbox) {
	ExpectWithOffset(1, k8sClient.Create(ctx, kt)).To(Succeed())
	reconcileKobo(ctx, kt.Name)
	finishMigration(ctx, migrationJob(ctx, kt.Name), true)
	reconcileKobo(ctx, kt.Name)
	for _, suffix := range deploymentSuffixes {
		markAvailable(ctx, kt.Name+suffix)
	}
	reconcileKobo(ctx, kt.Name)
	ExpectWithOffset(1, getKobo(ctx, kt.Name).Status.Phase).To(Equal(kobov1alpha1.PhaseReady))
}

func kpiImage(ctx context.Context, name string) string {
	return getDeployment(ctx, name+"-kpi").Spec.Template.Spec.Containers[0].Image
}

var _ = Describe("KoboToolbox migrations", func() {
	ctx := context.Background()

	It("migrates before creating any workload, then reports Ready at the new version", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)

		job := migrationJob(ctx, name)
		Expect(ownedBy(job, name)).To(BeTrue())
		Expect(job.Spec.Template.Spec.Containers[0].Command).To(Equal([]string{"./scripts/migrate.sh"}))
		expectGone(ctx, name+"-kpi", &appsv1.Deployment{})
		kt := getKobo(ctx, name)
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhaseMigrating))
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrated).Reason).To(Equal(ReasonRunning))
		Expect(condition(ctx, name, kobov1alpha1.ConditionDatabasesReachable).Status).To(Equal(metav1.ConditionTrue))

		finishMigration(ctx, job, true)
		reconcileKobo(ctx, name)
		kt = getKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrated).Status).To(Equal(metav1.ConditionTrue))
		Expect(kt.Status.LastMigration).NotTo(BeNil())
		Expect(kt.Status.LastMigration.KPI).To(Equal("2.026.07g"))
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhasePending))
		Expect(kt.Status.CurrentVersion).To(BeNil())
		Expect(kpiImage(ctx, name)).To(Equal(kobo.KPIImage + ":2.026.07g"))

		for _, suffix := range deploymentSuffixes {
			markAvailable(ctx, name+suffix)
		}
		reconcileKobo(ctx, name)
		kt = getKobo(ctx, name)
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhaseReady))
		Expect(kt.Status.CurrentVersion).To(Equal(&kt.Spec.Version))
		Expect(migrationJobs(ctx, name)).To(HaveLen(1), "the last Job is kept for its logs")
	})

	It("does not migrate again when settings the migration does not read change", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		job := migrationJob(ctx, name).Name

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) {
			kt.Spec.Networking.TrustedProxyCIDRs = []string{"10.0.0.0/8"}
			kt.Spec.Version.Enketo = "7.6.0"
		})
		Expect(migrationJob(ctx, name).Name).To(Equal(job))
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrated).Status).To(Equal(metav1.ConditionTrue))
	})

	It("keeps the old version running until the new one is migrated", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		oldJob := migrationJob(ctx, name).Name

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.Version.KPI = "2.026.08a" })
		Expect(migrationJobs(ctx, name)).To(HaveLen(2))
		Expect(kpiImage(ctx, name)).To(Equal(kobo.KPIImage+":2.026.07g"), "workloads wait for the migration")
		Expect(getKobo(ctx, name).Status.Phase).To(Equal(kobov1alpha1.PhaseMigrating))

		var newJob *batchv1.Job
		for _, j := range migrationJobs(ctx, name) {
			if j.Name != oldJob {
				newJob = &j
			}
		}
		Expect(newJob).NotTo(BeNil())
		Expect(newJob.Spec.Template.Spec.Containers[0].Image).To(Equal(kobo.KPIImage + ":2.026.08a"))
		finishMigration(ctx, newJob, true)
		reconcileKobo(ctx, name)

		Expect(kpiImage(ctx, name)).To(Equal(kobo.KPIImage + ":2.026.08a"))
		kt := getKobo(ctx, name)
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhaseUpgrading))
		Expect(kt.Status.CurrentVersion.KPI).To(Equal("2.026.07g"))
		Expect(migrationJobs(ctx, name)).To(ConsistOf(HaveField("Name", newJob.Name)), "older Jobs are removed")

		for _, suffix := range deploymentSuffixes {
			markAvailable(ctx, name+suffix)
		}
		reconcileKobo(ctx, name)
		kt = getKobo(ctx, name)
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhaseReady))
		Expect(kt.Status.CurrentVersion.KPI).To(Equal("2.026.08a"))
	})

	It("migrates again when the database moves", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		job := migrationJob(ctx, name).Name

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.Databases.Postgres.Host = "pg2.internal" })
		Expect(migrationJobs(ctx, name)).To(ContainElement(Not(HaveField("Name", job))))
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrated).Status).To(Equal(metav1.ConditionFalse))
	})

	It("keeps the old version when a migration fails, and retries once the Job is deleted", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		oldJob := migrationJob(ctx, name).Name
		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.Version.KPI = "2.026.08a" })

		var failed batchv1.Job
		for _, j := range migrationJobs(ctx, name) {
			if j.Name != oldJob {
				failed = j
			}
		}
		finishMigration(ctx, &failed, false)
		reconcileKobo(ctx, name)

		migrated := condition(ctx, name, kobov1alpha1.ConditionMigrated)
		Expect(migrated.Status).To(Equal(metav1.ConditionFalse))
		Expect(migrated.Reason).To(Equal(ReasonFailed))
		Expect(migrated.Message).To(ContainSubstring(failed.Name))
		kt := getKobo(ctx, name)
		Expect(kt.Status.Phase).To(Equal(kobov1alpha1.PhaseFailed))
		Expect(kt.Status.CurrentVersion.KPI).To(Equal("2.026.07g"))
		Expect(kpiImage(ctx, name)).To(Equal(kobo.KPIImage + ":2.026.07g"))

		reconcileKobo(ctx, name)
		Expect(migrationJobs(ctx, name)).To(HaveLen(2), "a failed migration is not retried on its own")

		Expect(k8sClient.Delete(ctx, &failed, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())
		reconcileKobo(ctx, name)
		retry := &batchv1.Job{}
		Expect(get(ctx, failed.Name, retry)).To(Succeed())
		Expect(retry.UID).NotTo(Equal(failed.UID))
		Expect(getKobo(ctx, name).Status.Phase).To(Equal(kobov1alpha1.PhaseMigrating))
	})

	It("flags a slow migration without stopping it", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		kt.Spec.Migration.WarnAfter = &metav1.Duration{Duration: 10 * time.Minute}
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrationSlow).Status).To(Equal(metav1.ConditionFalse))

		job := migrationJob(ctx, name)
		start := metav1.NewTime(time.Now().Add(-time.Hour))
		job.Status.StartTime = &start
		job.Status.Active = 1
		Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
		reconcileKobo(ctx, name)

		slow := condition(ctx, name, kobov1alpha1.ConditionMigrationSlow)
		Expect(slow.Status).To(Equal(metav1.ConditionTrue))
		Expect(slow.Message).To(ContainSubstring(job.Name))
		Expect(get(ctx, job.Name, &batchv1.Job{})).To(Succeed())
		Expect(getKobo(ctx, name).Status.Phase).To(Equal(kobov1alpha1.PhaseMigrating))

		finishMigration(ctx, migrationJob(ctx, name), true)
		reconcileKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionMigrationSlow)).To(BeNil())
	})

	It("waits for the databases before starting a migration", func() {
		name := uniqueName()
		reachDatabase = func(_ context.Context, ep kobo.Endpoint) error {
			if ep.Name == "Redis" {
				return errors.New("connection refused")
			}
			return nil
		}
		DeferCleanup(func() { reachDatabase = alwaysReachable })

		Expect(k8sClient.Create(ctx, newKobo(ctx, name))).To(Succeed())
		reconcileKobo(ctx, name)
		reachable := condition(ctx, name, kobov1alpha1.ConditionDatabasesReachable)
		Expect(reachable.Status).To(Equal(metav1.ConditionFalse))
		Expect(reachable.Message).To(ContainSubstring("Redis"))
		Expect(migrationJobs(ctx, name)).To(BeEmpty())
		Expect(getKobo(ctx, name).Status.Phase).To(Equal(kobov1alpha1.PhasePending))

		reachDatabase = alwaysReachable
		reconcileKobo(ctx, name)
		Expect(condition(ctx, name, kobov1alpha1.ConditionDatabasesReachable).Status).To(Equal(metav1.ConditionTrue))
		Expect(migrationJobs(ctx, name)).To(HaveLen(1))
	})

	It("refuses to take over a Job of the same name it does not own", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		Expect(k8sClient.Create(ctx, kt)).To(Succeed())
		reconcileKobo(ctx, name)
		job := migrationJob(ctx, name)
		Expect(k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))).To(Succeed())

		foreign := job.DeepCopy()
		foreign.ObjectMeta = metav1.ObjectMeta{Name: job.Name, Namespace: testNamespace}
		foreign.Spec.Selector = nil
		foreign.Spec.Template.Labels = nil
		foreign.Status = batchv1.JobStatus{}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		reconcileKobo(ctx, name)

		migrated := condition(ctx, name, kobov1alpha1.ConditionMigrated)
		Expect(migrated.Reason).To(Equal(ReasonNameConflict))
		Expect(getKobo(ctx, name).Status.Phase).To(Equal(kobov1alpha1.PhaseFailed))
	})
})

var _ = Describe("KoboToolbox deletion policy", func() {
	ctx := context.Background()

	It("gives the media claim to the KoboToolbox only with deletionPolicy Delete", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(claim.OwnerReferences).To(BeEmpty())

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.DeletionPolicy = kobov1alpha1.DeletionPolicyDelete })
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(ownedBy(claim, name)).To(BeTrue())

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.DeletionPolicy = kobov1alpha1.DeletionPolicyRetain })
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(claim.OwnerReferences).To(BeEmpty())
	})

	It("creates the claim owned when the policy is Delete from the start", func() {
		name := uniqueName()
		kt := newKobo(ctx, name)
		kt.Spec.DeletionPolicy = kobov1alpha1.DeletionPolicyDelete
		installKobo(ctx, kt)
		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(ownedBy(claim, name)).To(BeTrue())
	})

	It("applies the policy even while the configuration is invalid", func() {
		name := uniqueName()
		installKobo(ctx, newKobo(ctx, name))
		Expect(k8sClient.Delete(ctx, getSecret(ctx, name+"-redis"))).To(Succeed())

		updateKobo(ctx, name, func(kt *kobov1alpha1.KoboToolbox) { kt.Spec.DeletionPolicy = kobov1alpha1.DeletionPolicyDelete })
		Expect(condition(ctx, name, kobov1alpha1.ConditionConfigValid).Status).To(Equal(metav1.ConditionFalse))
		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(ownedBy(claim, name)).To(BeTrue())
	})

	It("never takes ownership of a claim it did not create", func() {
		name := uniqueName()
		Expect(k8sClient.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-media", Namespace: testNamespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
			},
		})).To(Succeed())
		kt := newKobo(ctx, name)
		kt.Spec.DeletionPolicy = kobov1alpha1.DeletionPolicyDelete
		installKobo(ctx, kt)

		claim := &corev1.PersistentVolumeClaim{}
		Expect(get(ctx, name+"-media", claim)).To(Succeed())
		Expect(claim.OwnerReferences).To(BeEmpty())
	})
})
