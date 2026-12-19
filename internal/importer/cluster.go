package importer

import (
	"bytes"
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Gather reads the release's newest deployed revision and the live objects it points at.
func Gather(ctx context.Context, c client.Reader, namespace, release string) (*Release, Live, error) {
	var live Live
	list := &corev1.SecretList{}
	if err := c.List(ctx, list, client.InNamespace(namespace), client.MatchingLabels{"owner": "helm", "name": release}); err != nil {
		return nil, live, err
	}
	rel, err := LatestDeployed(release, list.Items)
	if err != nil {
		return nil, live, err
	}
	v, err := parseValues(rel.Values)
	if err != nil {
		return nil, live, err
	}
	full := fullname(release, v)
	kpiName, enketoName := full+"-kpi", full+"-enketo"
	if v.KPI.ExistingSecret != "" {
		kpiName = v.KPI.ExistingSecret
	}
	if v.Enketo.ExistingSecret != "" {
		enketoName = v.Enketo.ExistingSecret
	}
	if live.KPISecret, err = secretData(ctx, c, namespace, kpiName); err != nil {
		return nil, live, err
	}
	if live.EnketoSecret, err = secretData(ctx, c, namespace, enketoName); err != nil {
		return nil, live, err
	}
	if live.MediaClaim, err = mediaClaim(ctx, c, namespace, v.KPI.ExtraVolumes); err != nil {
		return nil, live, err
	}
	return rel, live, nil
}

func secretData(ctx context.Context, c client.Reader, namespace, name string) (map[string]string, error) {
	s := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, s); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", name, err)
	}
	out := make(map[string]string, len(s.Data))
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out, nil
}

// mediaClaim finds the one claim mounted through kpi.extraVolumes. More than one means the
// layout is the user's own, which the import cannot map.
func mediaClaim(ctx context.Context, c client.Reader, namespace string, vols []corev1.Volume) (*corev1.PersistentVolumeClaim, error) {
	var names []string
	for _, v := range vols {
		if v.PersistentVolumeClaim != nil {
			names = append(names, v.PersistentVolumeClaim.ClaimName)
		}
	}
	switch len(names) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("kpi.extraVolumes mounts %d claims (%v); move the media onto one claim first", len(names), names)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: names[0]}, pvc); err != nil {
		return nil, fmt.Errorf("reading claim %s: %w", names[0], err)
	}
	return pvc, nil
}

// Apply creates the plan's Secrets and ConfigMaps. One that already exists with the same data
// is left alone, so an import can be run again; one with different data stops the import.
func Apply(ctx context.Context, c client.Client, plan *Plan) error {
	for _, s := range plan.Secrets {
		existing := &corev1.Secret{}
		if err := createOrMatch(ctx, c, s, existing, func() bool { return sameData(existing.Data, s.Data) }); err != nil {
			return err
		}
	}
	for _, cm := range plan.ConfigMaps {
		existing := &corev1.ConfigMap{}
		if err := createOrMatch(ctx, c, cm, existing, func() bool { return maps.Equal(existing.Data, cm.Data) }); err != nil {
			return err
		}
	}
	return nil
}

func createOrMatch(ctx context.Context, c client.Client, want, existing client.Object, same func() bool) error {
	err := c.Get(ctx, client.ObjectKeyFromObject(want), existing)
	switch {
	case apierrors.IsNotFound(err):
		return c.Create(ctx, want.DeepCopyObject().(client.Object))
	case err != nil:
		return err
	case !same():
		return fmt.Errorf("%s %s already exists with different data; delete it or import under another --name",
			kindOf(want), want.GetName())
	}
	return nil
}

func kindOf(o client.Object) string {
	if _, ok := o.(*corev1.Secret); ok {
		return "Secret"
	}
	return "ConfigMap"
}

func sameData(have, want map[string][]byte) bool {
	return maps.EqualFunc(have, want, bytes.Equal)
}
