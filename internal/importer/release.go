// Package importer turns a kobo-helm-chart release into a KoboToolbox and the Secrets it reads.
package importer

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strconv"

	corev1 "k8s.io/api/core/v1"
)

const (
	chartName         = "kobo"
	releaseSecretType = "helm.sh/release.v1"
	statusDeployed    = "deployed"
)

// Release is the part of a stored Helm release the import reads.
type Release struct {
	Name         string
	Namespace    string
	Revision     int
	Status       string
	ChartName    string
	ChartVersion string
	// Config is what the user set; Values is Config merged over the chart's Defaults.
	Config   map[string]any
	Defaults map[string]any
	Values   map[string]any
}

type storedRelease struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Version   int    `json:"version"`
	Info      struct {
		Status string `json:"status"`
	} `json:"info"`
	Chart struct {
		Metadata struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"metadata"`
		Values map[string]any `json:"values"`
	} `json:"chart"`
	Config map[string]any `json:"config"`
}

// DecodeRelease reads Helm's storage format: base64 of gzipped JSON, inside the Secret's own
// base64.
func DecodeRelease(data []byte) (*Release, error) {
	raw, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return nil, fmt.Errorf("release is not base64: %w", err)
	}
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("release: %w", err)
		}
		if raw, err = io.ReadAll(zr); err != nil {
			return nil, fmt.Errorf("release: %w", err)
		}
	}
	var s storedRelease
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("release is not JSON: %w", err)
	}
	if s.Config == nil {
		s.Config = map[string]any{}
	}
	return &Release{
		Name:         s.Name,
		Namespace:    s.Namespace,
		Revision:     s.Version,
		Status:       s.Info.Status,
		ChartName:    s.Chart.Metadata.Name,
		ChartVersion: s.Chart.Metadata.Version,
		Config:       s.Config,
		Defaults:     s.Chart.Values,
		Values:       coalesce(s.Chart.Values, s.Config),
	}, nil
}

// LatestDeployed picks the newest deployed revision among a release's storage Secrets.
func LatestDeployed(name string, secrets []corev1.Secret) (*Release, error) {
	var best *corev1.Secret
	bestRev := -1
	for i := range secrets {
		s := &secrets[i]
		if s.Type != releaseSecretType || s.Labels["name"] != name || s.Labels["status"] != statusDeployed {
			continue
		}
		rev, err := strconv.Atoi(s.Labels["version"])
		if err != nil {
			continue
		}
		if rev > bestRev {
			best, bestRev = s, rev
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no deployed revision of Helm release %q: finish or roll back a pending upgrade first", name)
	}
	rel, err := DecodeRelease(best.Data["release"])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", best.Name, err)
	}
	if rel.ChartName != chartName {
		return nil, fmt.Errorf("release %q uses chart %q, not kobo-helm-chart", name, rel.ChartName)
	}
	return rel, nil
}

// coalesce merges src over dst the way Helm does: maps merge key by key, and a null in src
// deletes the default.
func coalesce(dst, src map[string]any) map[string]any {
	out := maps.Clone(dst)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range src {
		if v == nil {
			delete(out, k)
			continue
		}
		sm, sok := v.(map[string]any)
		dm, dok := out[k].(map[string]any)
		if sok && dok {
			out[k] = coalesce(dm, sm)
			continue
		}
		out[k] = v
	}
	return out
}

// lookup walks a values path; ok is false if any step is missing.
func lookup(values map[string]any, path ...string) (any, bool) {
	var cur any = values
	for _, p := range path {
		m, isMap := cur.(map[string]any)
		if !isMap {
			return nil, false
		}
		var found bool
		if cur, found = m[p]; !found {
			return nil, false
		}
	}
	return cur, true
}
