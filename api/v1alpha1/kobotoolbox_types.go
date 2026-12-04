package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// KoboToolboxSpec defines the desired state of KoboToolbox.
type KoboToolboxSpec struct {
	// +required
	Version VersionSpec `json:"version"`

	// +required
	Hosts HostsSpec `json:"hosts"`

	// +required
	Databases DatabasesSpec `json:"databases"`

	// secretsRef names a Secret holding DJANGO_SECRET_KEY and ENKETO_API_KEY. Without it the
	// operator generates both once into the Secret <name>-keys and never regenerates them.
	// +optional
	SecretsRef *LocalSecretRef `json:"secretsRef,omitempty"`

	// +required
	Storage StorageSpec `json:"storage"`

	// +optional
	Networking NetworkingSpec `json:"networking,omitzero"`

	// +optional
	Components ComponentsSpec `json:"components,omitzero"`

	// +optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// +optional
	Migration MigrationSpec `json:"migration,omitzero"`

	// deletionPolicy decides what happens to the filesystem media claim the operator created when
	// the KoboToolbox is deleted. Retain keeps it; Delete removes it with the KoboToolbox.
	// +kubebuilder:validation:Enum=Retain;Delete
	// +kubebuilder:default=Retain
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

type DeletionPolicy string

const (
	DeletionPolicyRetain DeletionPolicy = "Retain"
	DeletionPolicyDelete DeletionPolicy = "Delete"
)

// MigrationSpec controls the Job that migrates the databases before a new KPI version or new
// database settings reach the workloads.
type MigrationSpec struct {
	// warnAfter sets MigrationSlow once a migration has run this long. It never stops one.
	// +kubebuilder:default="30m"
	// +optional
	WarnAfter *metav1.Duration `json:"warnAfter,omitempty"`

	// deadline stops a migration that runs longer, which then counts as failed. Unset, a
	// migration runs as long as it needs.
	// +optional
	Deadline *metav1.Duration `json:"deadline,omitempty"`
}

// VersionSpec pins the images. There are no defaults, so nothing upgrades unless someone
// changes these.
type VersionSpec struct {
	// kpi is the kobotoolbox/kpi image tag, e.g. 2.026.07g.
	// +kubebuilder:validation:MinLength=1
	// +required
	KPI string `json:"kpi"`

	// enketo is the Enketo Express image tag.
	// +kubebuilder:validation:MinLength=1
	// +required
	Enketo string `json:"enketo"`
}

// PublicURL is the public base URL of a component, e.g. https://kf.example.org.
// +kubebuilder:validation:MaxLength=2048
// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getScheme() in ['http', 'https'] && url(self).getHostname().size() > 0 && url(self).getEscapedPath().size() <= 1 && url(self).getQuery().size() == 0",message="must be an http(s) URL with a host and no path or query, e.g. https://kf.example.org"
type PublicURL string

type HostsSpec struct {
	// kpi is the public URL of the KPI web app (KOBOFORM_URL).
	// +required
	KPI PublicURL `json:"kpi"`

	// kobocat is the public URL OpenRosa clients such as KoboCollect use (KOBOCAT_URL).
	// +required
	Kobocat PublicURL `json:"kobocat"`

	// enketo is the public URL of Enketo web forms (ENKETO_URL).
	// +required
	Enketo PublicURL `json:"enketo"`
}

type DatabasesSpec struct {
	// +required
	Postgres PostgresSpec `json:"postgres"`

	// +required
	Mongo URLSource `json:"mongo"`

	// redis is one Redis or Valkey endpoint with no database number. The operator assigns the
	// numbers: 0 Enketo, 1 sessions, 2 Celery broker, 4 cache.
	// +required
	Redis URLSource `json:"redis"`
}

// PostgresSpec holds both the KPI and the KoboCAT databases. Set either host and
// credentialsSecretRef, or urlSecretRef.
// +kubebuilder:validation:XValidation:rule="has(self.host) != has(self.urlSecretRef)",message="set exactly one of host or urlSecretRef"
// +kubebuilder:validation:XValidation:rule="!has(self.host) || has(self.credentialsSecretRef)",message="credentialsSecretRef is required with host"
type PostgresSpec struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Host string `json:"host,omitempty"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=5432
	// +optional
	Port int32 `json:"port,omitempty"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:default=koboform
	// +optional
	KPIDatabase string `json:"kpiDatabase,omitempty"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:default=kobocat
	// +optional
	KobocatDatabase string `json:"kobocatDatabase,omitempty"`

	// credentialsSecretRef names a Secret with the keys username and password.
	// +optional
	CredentialsSecretRef *LocalSecretRef `json:"credentialsSecretRef,omitempty"`

	// urlSecretRef names a Secret with full URLs under DATABASE_URL and KC_DATABASE_URL, the
	// keys the Helm chart's existingSecret uses. postgres:// and postgresql:// become postgis://.
	// +optional
	URLSecretRef *LocalSecretRef `json:"urlSecretRef,omitempty"`
}

type URLSource struct {
	// +required
	URLSecretRef SecretKeyRef `json:"urlSecretRef"`
}

type LocalSecretRef struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Name string `json:"name"`
}

type SecretKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Name string `json:"name"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Key string `json:"key"`
}

// +kubebuilder:validation:XValidation:rule="has(self.s3) != has(self.filesystem)",message="set exactly one of s3 or filesystem"
type StorageSpec struct {
	// +optional
	S3 *S3Storage `json:"s3,omitempty"`

	// +optional
	Filesystem *FilesystemStorage `json:"filesystem,omitempty"`
}

type S3Storage struct {
	// bucket holds both KPI and KoboCAT media.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +required
	Bucket string `json:"bucket"`

	// +kubebuilder:validation:MaxLength=64
	// +optional
	Region string `json:"region,omitempty"`

	// credentialsSecretRef names a Secret with AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.
	// Leave it unset to use the pod's cloud identity.
	// +optional
	CredentialsSecretRef *LocalSecretRef `json:"credentialsSecretRef,omitempty"`
}

// FilesystemStorage is a ReadWriteMany claim: KPI and the workers are separate pods, so a
// ReadWriteOnce volume fails as soon as two of them land on different nodes.
type FilesystemStorage struct {
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`

	// +required
	Size resource.Quantity `json:"size"`
}

type NetworkingSpec struct {
	// ingress, when set, routes the three hosts to KPI and Enketo through one Ingress.
	// +optional
	Ingress *IngressSpec `json:"ingress,omitempty"`

	// trustedProxyCIDRs are the load balancer or ingress networks whose X-Forwarded-For
	// KPI's nginx trusts, so the client's address reaches KPI.
	// +kubebuilder:validation:XValidation:rule="self.all(c, isCIDR(c))",message="each entry must be a CIDR, e.g. 10.0.0.0/8"
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=43
	// +optional
	TrustedProxyCIDRs []string `json:"trustedProxyCIDRs,omitempty"`

	// openRosaOnKobocatOnly answers 404 for OpenRosa paths (formList, submission, ...) on the KPI
	// host, so clients configured with the wrong URL fail loudly. Only applies when the KPI and
	// KoboCAT hosts differ.
	// +kubebuilder:default=true
	// +optional
	OpenRosaOnKobocatOnly *bool `json:"openRosaOnKobocatOnly,omitempty"`
}

type IngressSpec struct {
	// +optional
	ClassName *string `json:"className,omitempty"`

	// tlsSecretName holds a certificate for all three hosts. Leave it unset when TLS ends
	// before the Ingress.
	// +optional
	TLSSecretName string `json:"tlsSecretName,omitempty"`

	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

type ComponentsSpec struct {
	// kpi is the web app: uWSGI with an nginx sidecar.
	// +optional
	KPI ScalableComponent `json:"kpi,omitzero"`

	// +optional
	Enketo ScalableComponent `json:"enketo,omitzero"`

	// +optional
	Workers WorkersSpec `json:"workers,omitzero"`

	// beat always runs one replica with the Recreate strategy, so scheduled tasks never fire twice.
	// +optional
	Beat Component `json:"beat,omitzero"`

	// +optional
	Flower FlowerComponent `json:"flower,omitzero"`
}

// WorkersSpec has one Celery worker pool per KPI queue.
type WorkersSpec struct {
	// +optional
	Main ScalableComponent `json:"main,omitzero"`

	// +optional
	LowPriority ScalableComponent `json:"lowPriority,omitzero"`

	// +optional
	Kobocat ScalableComponent `json:"kobocat,omitzero"`

	// +optional
	LongRunning ScalableComponent `json:"longRunning,omitzero"`
}

type FlowerComponent struct {
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	Component `json:",inline"`
}

type Component struct {
	// resources replaces the operator's default requests and limits for this component.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// affinity replaces the default, which requires amd64 nodes because the Kobo images are
	// amd64-only.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// extraEnv is added after the operator's variables and overrides any of them.
	// +optional
	ExtraEnv []corev1.EnvVar `json:"extraEnv,omitempty"`

	// +optional
	EnvFrom []corev1.EnvFromSource `json:"envFrom,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!(has(self.replicas) && has(self.autoscaling))",message="set replicas or autoscaling, not both"
type ScalableComponent struct {
	Component `json:",inline"`

	// replicas defaults to 1.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// +optional
	Autoscaling *AutoscalingSpec `json:"autoscaling,omitempty"`

	// +optional
	PodDisruptionBudget *PodDisruptionBudgetSpec `json:"podDisruptionBudget,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self.maxReplicas >= self.minReplicas",message="maxReplicas must be at least minReplicas"
// +kubebuilder:validation:XValidation:rule="has(self.targetCPU) || has(self.targetMemory)",message="set targetCPU, targetMemory or both"
type AutoscalingSpec struct {
	// +kubebuilder:validation:Minimum=1
	// +required
	MinReplicas int32 `json:"minReplicas"`

	// +kubebuilder:validation:Minimum=1
	// +required
	MaxReplicas int32 `json:"maxReplicas"`

	// targetCPU is the average CPU utilisation to hold, as a percentage of requests.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	TargetCPU *int32 `json:"targetCPU,omitempty"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	TargetMemory *int32 `json:"targetMemory,omitempty"`
}

type PodDisruptionBudgetSpec struct {
	// +required
	MinAvailable intstr.IntOrString `json:"minAvailable"`
}

// +kubebuilder:validation:Enum=Pending;Migrating;Upgrading;Ready;Degraded;Failed
type Phase string

const (
	PhasePending   Phase = "Pending"
	PhaseMigrating Phase = "Migrating"
	PhaseUpgrading Phase = "Upgrading"
	PhaseReady     Phase = "Ready"
	PhaseDegraded  Phase = "Degraded"
	PhaseFailed    Phase = "Failed"
)

// KoboToolboxStatus defines the observed state of KoboToolbox.
type KoboToolboxStatus struct {
	// +optional
	Phase Phase `json:"phase,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// currentVersion is the version every Deployment last rolled out to and became available on.
	// +optional
	CurrentVersion *VersionSpec `json:"currentVersion,omitempty"`

	// lastMigration is the last migration that succeeded. A new one runs when the KPI version or
	// the database URLs no longer match it.
	// +optional
	LastMigration *MigrationRecord `json:"lastMigration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

const (
	// ConditionConfigValid is False when a referenced Secret or key is missing, or a value in it
	// cannot be used.
	ConditionConfigValid = "ConfigValid"
	// ConditionSecretsReady is True once the keys and the component env Secrets are written.
	ConditionSecretsReady = "SecretsReady"
	// ConditionAvailable is True when every Deployment has rolled out and is available.
	ConditionAvailable = "Available"
	// ConditionDatabasesReachable is False when Postgres, MongoDB or Redis does not accept a
	// connection from the operator. A migration does not start until they do.
	ConditionDatabasesReachable = "DatabasesReachable"
	// ConditionMigrated is True when the databases are migrated for spec.version.kpi and the
	// current database URLs.
	ConditionMigrated = "Migrated"
	// ConditionMigrationSlow is True while a migration has run longer than spec.migration.warnAfter.
	ConditionMigrationSlow = "MigrationSlow"
)

type MigrationRecord struct {
	// +required
	KPI string `json:"kpi"`

	// hash covers the KPI version and the database URLs the migration ran against.
	// +required
	Hash string `json:"hash"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=kobo
// +kubebuilder:printcolumn:name="KPI",type=string,JSONPath=`.spec.version.kpi`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Config",type=string,JSONPath=`.status.conditions[?(@.type=="ConfigValid")].status`
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=`.status.conditions[?(@.type=="Available")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KoboToolbox is one KoboToolbox install: KPI, its Celery workers and beat, and Enketo.
type KoboToolbox struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec KoboToolboxSpec `json:"spec"`

	// +optional
	Status KoboToolboxStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

type KoboToolboxList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KoboToolbox `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KoboToolbox{}, &KoboToolboxList{})
		return nil
	})
}
