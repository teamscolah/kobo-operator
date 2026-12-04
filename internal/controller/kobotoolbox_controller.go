package controller

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kobov1alpha1 "github.com/teamscolah/kobo-operator/api/v1alpha1"
	"github.com/teamscolah/kobo-operator/internal/kobo"
)

const (
	ReasonMissingSecret = "MissingSecret"
	ReasonInvalidConfig = "InvalidConfig"
	ReasonNameConflict  = "NameConflict"
	ReasonReady         = "Ready"
	ReasonProgressing   = "Progressing"

	keyDjangoSecret = "DJANGO_SECRET_KEY"
	keyEnketoAPIKey = "ENKETO_API_KEY"
	keyUsername     = "username"
	keyPassword     = "password"

	labelManagedBy = "app.kubernetes.io/managed-by"
	labelInstance  = "app.kubernetes.io/instance"
	managerName    = "kobo-operator"
)

type KoboToolboxReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Reach checks that a database accepts connections. Nil dials it over TCP.
	Reach func(context.Context, kobo.Endpoint) error
}

// configError is a problem with what the KoboToolbox points at. It is reported in status and
// retried when a referenced Secret changes, not by requeueing.
type configError struct {
	condition, reason, message string
}

func (e *configError) Error() string { return e.message }

// +kubebuilder:rbac:groups=kobo.scolah.com,resources=kobotoolboxes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kobo.scolah.com,resources=kobotoolboxes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kobo.scolah.com,resources=kobotoolboxes/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets;configmaps,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=autoscaling,resources=horizontalpodautoscalers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch;create;update;patch;delete

func (r *KoboToolboxReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	kt := &kobov1alpha1.KoboToolbox{}
	if err := r.Get(ctx, req.NamespacedName, kt); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if err := r.applyDeletionPolicy(ctx, kt); err != nil {
		return ctrl.Result{}, err
	}

	var requeue time.Duration
	kpiEnv, enketoEnv, err := r.reconcileConfig(ctx, kt)
	if err == nil {
		setCondition(kt, kobov1alpha1.ConditionSecretsReady, metav1.ConditionTrue, ReasonReady, "keys and component environments are written")
		var migrated bool
		migrated, requeue, err = r.reconcileMigration(ctx, kt, kpiEnv)
		if err == nil && migrated {
			err = r.reconcileWorkloads(ctx, kt, kpiEnv, enketoEnv)
		}
	}
	var cfgErr *configError
	switch {
	case errors.As(err, &cfgErr):
		log.Info("configuration not usable", "reason", cfgErr.reason, "message", cfgErr.message)
		setCondition(kt, cfgErr.condition, metav1.ConditionFalse, cfgErr.reason, cfgErr.message)
		if cfgErr.condition == kobov1alpha1.ConditionConfigValid {
			meta.RemoveStatusCondition(&kt.Status.Conditions, kobov1alpha1.ConditionSecretsReady)
		}
	case err != nil:
		return ctrl.Result{}, err
	}

	kt.Status.ObservedGeneration = kt.Generation
	kt.Status.Phase = phase(kt)
	return ctrl.Result{RequeueAfter: requeue}, r.Status().Update(ctx, kt)
}

func (r *KoboToolboxReconciler) reconcileConfig(ctx context.Context, kt *kobov1alpha1.KoboToolbox) (kobo.Env, kobo.Env, error) {
	var none kobo.Env
	in, err := r.resolveInputs(ctx, kt)
	if err != nil {
		return none, none, err
	}
	kpiEnv, err := kobo.KPIEnv(kt, in)
	if err != nil {
		return none, none, invalid(err.Error())
	}
	enketoEnv, err := kobo.EnketoEnv(kt, in)
	if err != nil {
		return none, none, invalid(err.Error())
	}
	setCondition(kt, kobov1alpha1.ConditionConfigValid, metav1.ConditionTrue, ReasonReady, "all referenced Secrets resolve")

	for _, obj := range []struct {
		suffix string
		env    kobo.Env
	}{{kobo.KPIEnvName(kt), kpiEnv}, {kobo.EnketoEnvName(kt), enketoEnv}} {
		if err := r.applyOwned(ctx, kt, &corev1.Secret{}, obj.suffix, func(o client.Object) {
			o.(*corev1.Secret).Data = toBytes(obj.env.Secret)
		}); err != nil {
			return none, none, err
		}
		if err := r.applyOwned(ctx, kt, &corev1.ConfigMap{}, obj.suffix, func(o client.Object) {
			o.(*corev1.ConfigMap).Data = maps.Clone(obj.env.Config)
		}); err != nil {
			return none, none, err
		}
	}
	return kpiEnv, enketoEnv, nil
}

func (r *KoboToolboxReconciler) reconcileWorkloads(ctx context.Context, kt *kobov1alpha1.KoboToolbox, kpiEnv, enketoEnv kobo.Env) error {
	err := r.applyWorkloads(ctx, kt, kpiEnv, enketoEnv)
	if cfgErr, ok := errors.AsType[*configError](err); ok {
		cfgErr.condition = kobov1alpha1.ConditionAvailable
	}
	return err
}

func (r *KoboToolboxReconciler) applyWorkloads(ctx context.Context, kt *kobov1alpha1.KoboToolbox, kpiEnv, enketoEnv kobo.Env) error {
	files, err := kobo.KPIFiles(kt)
	if err != nil {
		return invalid(err.Error())
	}
	if err := r.applyOwned(ctx, kt, &corev1.ConfigMap{}, kobo.KPIFilesName(kt), func(o client.Object) {
		o.(*corev1.ConfigMap).Data = files
	}); err != nil {
		return err
	}
	if kt.Spec.Storage.Filesystem != nil {
		if err := r.ensureMediaClaim(ctx, kt); err != nil {
			return err
		}
	}

	hashes := kobo.Hashes{
		KPI:    kobo.Hash(kpiEnv.Config, kpiEnv.Secret),
		KPIWeb: kobo.Hash(kpiEnv.Config, kpiEnv.Secret, files),
		Enketo: kobo.Hash(enketoEnv.Config, enketoEnv.Secret),
	}
	var notReady []string
	for _, wl := range kobo.Workloads(kt, hashes) {
		desired := wl.Deployment
		live := &appsv1.Deployment{}
		if err := r.applyOwned(ctx, kt, live, desired.Name, func(o client.Object) {
			d := o.(*appsv1.Deployment)
			if d.Spec.Selector == nil {
				d.Spec.Selector = desired.Spec.Selector
			}
			if desired.Spec.Replicas != nil {
				d.Spec.Replicas = desired.Spec.Replicas
			}
			d.Spec.Strategy = desired.Spec.Strategy
			d.Spec.Template = desired.Spec.Template
		}); err != nil {
			return err
		}
		if !deploymentAvailable(live) {
			notReady = append(notReady, live.Name)
		}
		if err := r.reconcileScaling(ctx, kt, desired, wl.Scaling); err != nil {
			return err
		}
	}
	if !kt.Spec.Components.Flower.Enabled {
		if err := r.deleteOwned(ctx, kt, &appsv1.Deployment{}, kobo.FlowerName(kt)); err != nil {
			return err
		}
		if err := r.deleteOwned(ctx, kt, &corev1.Service{}, kobo.FlowerName(kt)); err != nil {
			return err
		}
	}

	for _, desired := range kobo.Services(kt) {
		if err := r.applyOwned(ctx, kt, &corev1.Service{}, desired.Name, func(o client.Object) {
			svc := o.(*corev1.Service)
			svc.Spec.Selector = desired.Spec.Selector
			svc.Spec.Ports = desired.Spec.Ports
		}); err != nil {
			return err
		}
	}

	if desired := kobo.Ingress(kt); desired != nil {
		if err := r.applyOwned(ctx, kt, &networkingv1.Ingress{}, desired.Name, func(o client.Object) {
			ing := o.(*networkingv1.Ingress)
			ing.Annotations = desired.Annotations
			ing.Spec = desired.Spec
		}); err != nil {
			return err
		}
	} else if err := r.deleteOwned(ctx, kt, &networkingv1.Ingress{}, kt.Name); err != nil {
		return err
	}

	if len(notReady) > 0 {
		setCondition(kt, kobov1alpha1.ConditionAvailable, metav1.ConditionFalse, ReasonProgressing,
			fmt.Sprintf("waiting for %s", strings.Join(notReady, ", ")))
	} else {
		setCondition(kt, kobov1alpha1.ConditionAvailable, metav1.ConditionTrue, ReasonReady, "every Deployment is rolled out and available")
		version := kt.Spec.Version
		kt.Status.CurrentVersion = &version
	}
	return nil
}

// reconcileScaling also removes an HPA or PDB the spec no longer asks for.
func (r *KoboToolboxReconciler) reconcileScaling(ctx context.Context, kt *kobov1alpha1.KoboToolbox, d *appsv1.Deployment, s *kobov1alpha1.ScalableComponent) error {
	var autoscaling *kobov1alpha1.AutoscalingSpec
	var budget *kobov1alpha1.PodDisruptionBudgetSpec
	if s != nil {
		autoscaling, budget = s.Autoscaling, s.PodDisruptionBudget
	}
	if autoscaling != nil {
		desired := kobo.HPA(d, autoscaling)
		if err := r.applyOwned(ctx, kt, &autoscalingv2.HorizontalPodAutoscaler{}, desired.Name, func(o client.Object) {
			o.(*autoscalingv2.HorizontalPodAutoscaler).Spec = desired.Spec
		}); err != nil {
			return err
		}
	} else if err := r.deleteOwned(ctx, kt, &autoscalingv2.HorizontalPodAutoscaler{}, d.Name); err != nil {
		return err
	}
	if budget != nil {
		desired := kobo.PDB(d, budget)
		return r.applyOwned(ctx, kt, &policyv1.PodDisruptionBudget{}, desired.Name, func(o client.Object) {
			o.(*policyv1.PodDisruptionBudget).Spec = desired.Spec
		})
	}
	return r.deleteOwned(ctx, kt, &policyv1.PodDisruptionBudget{}, d.Name)
}

// ensureMediaClaim gives the claim an owner only with deletionPolicy Delete, so by default deleting
// the KoboToolbox keeps the media. An existing claim of that name is used as-is.
func (r *KoboToolboxReconciler) ensureMediaClaim(ctx context.Context, kt *kobov1alpha1.KoboToolbox) error {
	claim := kobo.MediaClaim(kt)
	err := r.Get(ctx, client.ObjectKeyFromObject(claim), &corev1.PersistentVolumeClaim{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	claim.Labels = managedLabels(kt)
	if kt.Spec.DeletionPolicy == kobov1alpha1.DeletionPolicyDelete {
		if err := controllerutil.SetControllerReference(kt, claim, r.Scheme); err != nil {
			return err
		}
	}
	return r.Create(ctx, claim)
}

func deploymentAvailable(d *appsv1.Deployment) bool {
	if d.Status.ObservedGeneration < d.Generation {
		return false
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable {
			return c.Status == corev1.ConditionTrue && d.Status.UpdatedReplicas == d.Status.Replicas
		}
	}
	return false
}

func (r *KoboToolboxReconciler) resolveInputs(ctx context.Context, kt *kobov1alpha1.KoboToolbox) (kobo.Inputs, error) {
	var in kobo.Inputs
	var err error
	read := func(name, key string) string {
		if err != nil {
			return ""
		}
		var v string
		v, err = r.secretValue(ctx, kt.Namespace, name, key)
		return v
	}

	pg := kt.Spec.Databases.Postgres
	if pg.URLSecretRef != nil {
		in.DatabaseURL = read(pg.URLSecretRef.Name, "DATABASE_URL")
		in.KobocatDatabaseURL = read(pg.URLSecretRef.Name, "KC_DATABASE_URL")
	} else if pg.CredentialsSecretRef != nil {
		in.PostgresUser = read(pg.CredentialsSecretRef.Name, keyUsername)
		in.PostgresPassword = read(pg.CredentialsSecretRef.Name, keyPassword)
	}
	in.MongoURL = read(kt.Spec.Databases.Mongo.URLSecretRef.Name, kt.Spec.Databases.Mongo.URLSecretRef.Key)
	in.RedisURL = read(kt.Spec.Databases.Redis.URLSecretRef.Name, kt.Spec.Databases.Redis.URLSecretRef.Key)
	if s3 := kt.Spec.Storage.S3; s3 != nil && s3.CredentialsSecretRef != nil {
		in.AWSAccessKeyID = read(s3.CredentialsSecretRef.Name, "AWS_ACCESS_KEY_ID")
		in.AWSSecretAccessKey = read(s3.CredentialsSecretRef.Name, "AWS_SECRET_ACCESS_KEY")
	}
	if kt.Spec.SecretsRef != nil {
		in.DjangoSecretKey = read(kt.Spec.SecretsRef.Name, keyDjangoSecret)
		in.EnketoAPIKey = read(kt.Spec.SecretsRef.Name, keyEnketoAPIKey)
	}
	if err != nil {
		return in, err
	}

	if kt.Spec.SecretsRef == nil {
		keys, err := r.ensureKeys(ctx, kt)
		if err != nil {
			return in, err
		}
		in.DjangoSecretKey = keys[keyDjangoSecret]
		in.EnketoAPIKey = keys[keyEnketoAPIKey]
	}
	return in, nil
}

func (r *KoboToolboxReconciler) secretValue(ctx context.Context, namespace, name, key string) (string, error) {
	s := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, s); err != nil {
		if apierrors.IsNotFound(err) {
			return "", missing(fmt.Sprintf("Secret %s not found", name))
		}
		return "", err
	}
	v, ok := s.Data[key]
	if !ok {
		return "", missing(fmt.Sprintf("Secret %s has no key %s", name, key))
	}
	return string(v), nil
}

// ensureKeys never overwrites a value and gives the Secret no owner, so the keys outlive a
// deleted KoboToolbox and a re-created one with the same name picks them up again. It only
// fills in keys on a Secret it created itself.
func (r *KoboToolboxReconciler) ensureKeys(ctx context.Context, kt *kobov1alpha1.KoboToolbox) (map[string]string, error) {
	name := kt.Name + "-keys"
	s := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: kt.Namespace, Name: name}, s)
	if apierrors.IsNotFound(err) {
		s = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kt.Namespace, Labels: managedLabels(kt)},
			Data:       map[string][]byte{},
		}
		if err := fillKeys(s); err != nil {
			return nil, err
		}
		if err := r.Create(ctx, s); err != nil {
			return nil, err
		}
		return fromBytes(s.Data), nil
	}
	if err != nil {
		return nil, err
	}

	if s.Data[keyDjangoSecret] == nil || s.Data[keyEnketoAPIKey] == nil {
		if s.Labels[labelManagedBy] != managerName {
			return nil, missing(fmt.Sprintf("Secret %s exists without %s and %s, and was not created by %s", name, keyDjangoSecret, keyEnketoAPIKey, managerName))
		}
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		if err := fillKeys(s); err != nil {
			return nil, err
		}
		if err := r.Update(ctx, s); err != nil {
			return nil, err
		}
	}
	return fromBytes(s.Data), nil
}

func fillKeys(s *corev1.Secret) error {
	for _, k := range []string{keyDjangoSecret, keyEnketoAPIKey} {
		if s.Data[k] != nil {
			continue
		}
		v, err := randomKey()
		if err != nil {
			return err
		}
		s.Data[k] = []byte(v)
	}
	return nil
}

func randomKey() (string, error) {
	b := make([]byte, 48)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// applyOwned refuses to touch an object of that name it does not control, so a user's own
// Secret is never overwritten or later garbage-collected with the KoboToolbox.
func (r *KoboToolboxReconciler) applyOwned(ctx context.Context, kt *kobov1alpha1.KoboToolbox, obj client.Object, name string, fill func(client.Object)) error {
	obj.SetName(name)
	obj.SetNamespace(kt.Namespace)
	err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil && !metav1.IsControlledBy(obj, kt) {
		return &configError{
			condition: kobov1alpha1.ConditionSecretsReady,
			reason:    ReasonNameConflict,
			message:   fmt.Sprintf("%T %s already exists and is not managed by this KoboToolbox", obj, name),
		}
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		obj.SetLabels(managedLabels(kt))
		fill(obj)
		return controllerutil.SetControllerReference(kt, obj, r.Scheme)
	})
	return err
}

// deleteOwned leaves an object of that name alone unless this KoboToolbox controls it.
func (r *KoboToolboxReconciler) deleteOwned(ctx context.Context, kt *kobov1alpha1.KoboToolbox, obj client.Object, name string) error {
	obj.SetName(name)
	obj.SetNamespace(kt.Namespace)
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, kt) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, obj))
}

func referencedSecrets(kt *kobov1alpha1.KoboToolbox) []string {
	names := []string{
		kt.Spec.Databases.Mongo.URLSecretRef.Name,
		kt.Spec.Databases.Redis.URLSecretRef.Name,
	}
	for _, ref := range []*kobov1alpha1.LocalSecretRef{
		kt.Spec.Databases.Postgres.CredentialsSecretRef,
		kt.Spec.Databases.Postgres.URLSecretRef,
		kt.Spec.SecretsRef,
	} {
		if ref != nil {
			names = append(names, ref.Name)
		}
	}
	if s3 := kt.Spec.Storage.S3; s3 != nil && s3.CredentialsSecretRef != nil {
		names = append(names, s3.CredentialsSecretRef.Name)
	}
	return append(names, kt.Name+"-keys")
}

func (r *KoboToolboxReconciler) requestsForSecret(ctx context.Context, secret client.Object) []reconcile.Request {
	list := &kobov1alpha1.KoboToolboxList{}
	if err := r.List(ctx, list, client.InNamespace(secret.GetNamespace())); err != nil {
		logf.FromContext(ctx).Error(err, "listing KoboToolboxes for a Secret change")
		return nil
	}
	var requests []reconcile.Request
	for i := range list.Items {
		for _, name := range referencedSecrets(&list.Items[i]) {
			if name == secret.GetName() {
				requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
				break
			}
		}
	}
	return requests
}

func (r *KoboToolboxReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kobov1alpha1.KoboToolbox{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Service{}).
		Owns(&appsv1.Deployment{}).
		Owns(&networkingv1.Ingress{}).
		Owns(&autoscalingv2.HorizontalPodAutoscaler{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Owns(&batchv1.Job{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.requestsForSecret)).
		Named("kobotoolbox").
		Complete(r)
}

func missing(message string) error {
	return &configError{condition: kobov1alpha1.ConditionConfigValid, reason: ReasonMissingSecret, message: message}
}

func invalid(message string) error {
	return &configError{condition: kobov1alpha1.ConditionConfigValid, reason: ReasonInvalidConfig, message: message}
}

func setCondition(kt *kobov1alpha1.KoboToolbox, condType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&kt.Status.Conditions, metav1.Condition{
		Type: condType, Status: status, Reason: reason, Message: message, ObservedGeneration: kt.Generation,
	})
}

func managedLabels(kt *kobov1alpha1.KoboToolbox) map[string]string {
	return map[string]string{labelManagedBy: managerName, labelInstance: kt.Name}
}

func toBytes(m map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

func fromBytes(m map[string][]byte) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}
