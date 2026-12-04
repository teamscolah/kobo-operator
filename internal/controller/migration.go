package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

const (
	ReasonRunning             = "Running"
	ReasonFailed              = "Failed"
	ReasonUnreachable         = "Unreachable"
	ReasonWaitingForDatabases = "WaitingForDatabases"
	ReasonWarnAfterExceeded   = "WarnAfterExceeded"

	defaultWarnAfter    = 30 * time.Minute
	databaseRetry       = 30 * time.Second
	dialTimeout         = 3 * time.Second
	mongoSRVService     = "mongodb"
	mongoDefaultPort    = 27017
	minMigrationRequeue = time.Second
)

// reconcileMigration reports whether the databases are migrated for the current spec, so the
// workloads may roll, and how soon to look again while a migration is pending.
func (r *KoboToolboxReconciler) reconcileMigration(ctx context.Context, kt *kobov1alpha1.KoboToolbox, kpiEnv kobo.Env) (bool, time.Duration, error) {
	endpoints, err := kobo.DatabaseEndpoints(kpiEnv)
	if err != nil {
		return false, 0, invalid(err.Error())
	}
	reachable := r.checkDatabases(ctx, kt, endpoints)

	hash := kobo.MigrationHash(kt, kpiEnv)
	name := kobo.MigrationJobName(kt, hash)
	if last := kt.Status.LastMigration; last != nil && last.Hash == hash {
		r.markMigrated(kt)
		return true, 0, r.pruneMigrationJobs(ctx, kt, name)
	}

	job := &batchv1.Job{}
	err = r.Get(ctx, client.ObjectKey{Namespace: kt.Namespace, Name: name}, job)
	if apierrors.IsNotFound(err) {
		if !reachable {
			setCondition(kt, kobov1alpha1.ConditionMigrated, metav1.ConditionFalse, ReasonWaitingForDatabases,
				"waiting for the databases before migrating for KPI "+kt.Spec.Version.KPI)
			return false, databaseRetry, nil
		}
		job = kobo.MigrationJob(kt, hash)
		if err := controllerutil.SetControllerReference(kt, job, r.Scheme); err != nil {
			return false, 0, err
		}
		if err := r.Create(ctx, job); err != nil {
			return false, 0, err
		}
	} else if err != nil {
		return false, 0, err
	}
	if !metav1.IsControlledBy(job, kt) {
		return false, 0, &configError{
			condition: kobov1alpha1.ConditionMigrated,
			reason:    ReasonNameConflict,
			message:   fmt.Sprintf("Job %s already exists and is not managed by this KoboToolbox", name),
		}
	}

	switch kobo.MigrationState(job) {
	case kobo.JobSucceeded:
		kt.Status.LastMigration = &kobov1alpha1.MigrationRecord{KPI: kt.Spec.Version.KPI, Hash: hash}
		r.markMigrated(kt)
		return true, 0, r.pruneMigrationJobs(ctx, kt, name)
	case kobo.JobFailed:
		meta.RemoveStatusCondition(&kt.Status.Conditions, kobov1alpha1.ConditionMigrationSlow)
		setCondition(kt, kobov1alpha1.ConditionMigrated, metav1.ConditionFalse, ReasonFailed, fmt.Sprintf(
			"migration Job %s for KPI %s failed and the workloads were left as they are. Read its logs, then delete the Job to retry",
			name, kt.Spec.Version.KPI))
		return false, 0, nil
	}

	setCondition(kt, kobov1alpha1.ConditionMigrated, metav1.ConditionFalse, ReasonRunning,
		fmt.Sprintf("migration Job %s is migrating the databases for KPI %s", name, kt.Spec.Version.KPI))
	warnAfter := defaultWarnAfter
	if w := kt.Spec.Migration.WarnAfter; w != nil {
		warnAfter = w.Duration
	}
	started := job.CreationTimestamp.Time
	if job.Status.StartTime != nil {
		started = job.Status.StartTime.Time
	}
	elapsed := time.Since(started)
	if elapsed >= warnAfter {
		setCondition(kt, kobov1alpha1.ConditionMigrationSlow, metav1.ConditionTrue, ReasonWarnAfterExceeded,
			fmt.Sprintf("migration Job %s has run for %s", name, elapsed.Round(time.Minute)))
		return false, 0, nil
	}
	setCondition(kt, kobov1alpha1.ConditionMigrationSlow, metav1.ConditionFalse, ReasonRunning,
		fmt.Sprintf("migration Job %s has run for less than %s", name, warnAfter))
	return false, max(warnAfter-elapsed, minMigrationRequeue), nil
}

func (r *KoboToolboxReconciler) markMigrated(kt *kobov1alpha1.KoboToolbox) {
	meta.RemoveStatusCondition(&kt.Status.Conditions, kobov1alpha1.ConditionMigrationSlow)
	setCondition(kt, kobov1alpha1.ConditionMigrated, metav1.ConditionTrue, ReasonReady,
		"the databases are migrated for KPI "+kt.Spec.Version.KPI)
}

// pruneMigrationJobs keeps only the Job behind the current migration, for its logs.
func (r *KoboToolboxReconciler) pruneMigrationJobs(ctx context.Context, kt *kobov1alpha1.KoboToolbox, keep string) error {
	list := &batchv1.JobList{}
	if err := r.List(ctx, list, client.InNamespace(kt.Namespace), client.MatchingLabels{
		kobo.LabelInstance: kt.Name, kobo.LabelComponent: kobo.ComponentMigration,
	}); err != nil {
		return err
	}
	for i := range list.Items {
		job := &list.Items[i]
		if job.Name == keep || !metav1.IsControlledBy(job, kt) {
			continue
		}
		if err := r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}

func (r *KoboToolboxReconciler) checkDatabases(ctx context.Context, kt *kobov1alpha1.KoboToolbox, endpoints []kobo.Endpoint) bool {
	reach := r.Reach
	if reach == nil {
		reach = dialDatabase
	}
	var failures []string
	for _, ep := range endpoints {
		if err := reach(ctx, ep); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", ep.Name, err))
		}
	}
	if len(failures) > 0 {
		setCondition(kt, kobov1alpha1.ConditionDatabasesReachable, metav1.ConditionFalse, ReasonUnreachable, strings.Join(failures, "; "))
		return false
	}
	setCondition(kt, kobov1alpha1.ConditionDatabasesReachable, metav1.ConditionTrue, ReasonReady, "Postgres, MongoDB and Redis accept connections")
	return true
}

func dialDatabase(ctx context.Context, ep kobo.Endpoint) error {
	addresses := ep.Addresses
	if ep.SRV != "" {
		_, records, err := net.DefaultResolver.LookupSRV(ctx, mongoSRVService, "tcp", ep.SRV)
		if err != nil {
			return err
		}
		for _, rec := range records {
			port := rec.Port
			if port == 0 {
				port = mongoDefaultPort
			}
			addresses = append(addresses, net.JoinHostPort(strings.TrimSuffix(rec.Target, "."), strconv.Itoa(int(port))))
		}
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	err := errors.New("no address to connect to")
	for _, addr := range addresses {
		var conn net.Conn
		if conn, err = dialer.DialContext(ctx, "tcp", addr); err == nil {
			return conn.Close()
		}
	}
	return err
}

// applyDeletionPolicy runs before anything is validated, so a KoboToolbox with a broken spec still
// gets the policy it asks for. Only a claim this operator created for this KoboToolbox is touched.
func (r *KoboToolboxReconciler) applyDeletionPolicy(ctx context.Context, kt *kobov1alpha1.KoboToolbox) error {
	if kt.Spec.Storage.Filesystem == nil {
		return nil
	}
	claim := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, client.ObjectKey{Namespace: kt.Namespace, Name: kobo.MediaClaimName(kt)}, claim)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	if claim.Labels[labelManagedBy] != managerName || claim.Labels[labelInstance] != kt.Name {
		return nil
	}
	want := kt.Spec.DeletionPolicy == kobov1alpha1.DeletionPolicyDelete
	if metav1.IsControlledBy(claim, kt) == want {
		return nil
	}
	if want {
		err = controllerutil.SetControllerReference(kt, claim, r.Scheme)
	} else {
		err = controllerutil.RemoveControllerReference(kt, claim, r.Scheme)
	}
	if err != nil {
		return err
	}
	return r.Update(ctx, claim)
}

func phase(kt *kobov1alpha1.KoboToolbox) kobov1alpha1.Phase {
	conds := kt.Status.Conditions
	for _, t := range []string{kobov1alpha1.ConditionConfigValid, kobov1alpha1.ConditionSecretsReady} {
		if meta.IsStatusConditionFalse(conds, t) {
			return kobov1alpha1.PhaseFailed
		}
	}
	if migrated := meta.FindStatusCondition(conds, kobov1alpha1.ConditionMigrated); migrated != nil && migrated.Status == metav1.ConditionFalse {
		switch migrated.Reason {
		case ReasonFailed, ReasonNameConflict:
			return kobov1alpha1.PhaseFailed
		case ReasonRunning:
			return kobov1alpha1.PhaseMigrating
		}
	}
	switch {
	case meta.IsStatusConditionTrue(conds, kobov1alpha1.ConditionAvailable) && kt.Status.CurrentVersion != nil && *kt.Status.CurrentVersion == kt.Spec.Version:
		return kobov1alpha1.PhaseReady
	case kt.Status.CurrentVersion == nil:
		return kobov1alpha1.PhasePending
	case *kt.Status.CurrentVersion != kt.Spec.Version:
		return kobov1alpha1.PhaseUpgrading
	}
	return kobov1alpha1.PhaseDegraded
}
