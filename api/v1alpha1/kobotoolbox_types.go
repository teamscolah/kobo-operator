package v1alpha1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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

// KoboToolboxStatus defines the observed state of KoboToolbox.
type KoboToolboxStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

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
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=kobo
// +kubebuilder:printcolumn:name="KPI",type=string,JSONPath=`.spec.version.kpi`
// +kubebuilder:printcolumn:name="Config",type=string,JSONPath=`.status.conditions[?(@.type=="ConfigValid")].status`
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
