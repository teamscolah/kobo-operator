package controller

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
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

func (r *KoboToolboxReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	kt := &kobov1alpha1.KoboToolbox{}
	if err := r.Get(ctx, req.NamespacedName, kt); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	err := r.reconcileConfig(ctx, kt)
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
	default:
		setCondition(kt, kobov1alpha1.ConditionSecretsReady, metav1.ConditionTrue, ReasonReady, "keys and component environments are written")
	}

	kt.Status.ObservedGeneration = kt.Generation
	return ctrl.Result{}, r.Status().Update(ctx, kt)
}

func (r *KoboToolboxReconciler) reconcileConfig(ctx context.Context, kt *kobov1alpha1.KoboToolbox) error {
	in, err := r.resolveInputs(ctx, kt)
	if err != nil {
		return err
	}
	kpiEnv, err := kobo.KPIEnv(kt, in)
	if err != nil {
		return invalid(err.Error())
	}
	enketoEnv, err := kobo.EnketoEnv(kt, in)
	if err != nil {
		return invalid(err.Error())
	}
	setCondition(kt, kobov1alpha1.ConditionConfigValid, metav1.ConditionTrue, ReasonReady, "all referenced Secrets resolve")

	for _, obj := range []struct {
		suffix string
		env    kobo.Env
	}{{"-kpi-env", kpiEnv}, {"-enketo-env", enketoEnv}} {
		if err := r.applyOwned(ctx, kt, &corev1.Secret{}, kt.Name+obj.suffix, func(o client.Object) {
			o.(*corev1.Secret).Data = toBytes(obj.env.Secret)
		}); err != nil {
			return err
		}
		if err := r.applyOwned(ctx, kt, &corev1.ConfigMap{}, kt.Name+obj.suffix, func(o client.Object) {
			o.(*corev1.ConfigMap).Data = maps.Clone(obj.env.Config)
		}); err != nil {
			return err
		}
	}
	return nil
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
