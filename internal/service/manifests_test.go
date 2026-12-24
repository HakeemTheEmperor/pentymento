// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
)

// readManifests decodes every document of a manifest file under deploy/.
func readManifests(t *testing.T, parts ...string) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(append([]string{"..", "..", "deploy"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	dec := yaml.NewDecoder(f)
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("%s: %v", filepath.Join(parts...), err)
		}
		out = append(out, doc)
	}
}

// at walks nested maps and lists by key or index.
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[k]
		case int:
			l, ok := v.([]any)
			if !ok || k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

// TestDeployment checks the example Deployment against PRD 7.14 and SDD
// 9.7: two replicas, 45 s to stop, non-root, the health port's probes on
// the pod IP.
func TestDeployment(t *testing.T) {
	docs := readManifests(t, "kubernetes", "deployment.yaml")
	if len(docs) != 1 {
		t.Fatalf("%d documents", len(docs))
	}
	d := docs[0]
	pod := at(d, "spec", "template", "spec")
	c := at(pod, "containers", 0)
	for name, tc := range map[string]struct{ got, want any }{
		"replicas":       {at(d, "spec", "replicas"), 2},
		"grace period":   {at(pod, "terminationGracePeriodSeconds"), 45},
		"non-root":       {at(pod, "securityContext", "runAsNonRoot"), true},
		"user":           {at(pod, "securityContext", "runAsUser"), 65532},
		"read-only root": {at(c, "securityContext", "readOnlyRootFilesystem"), true},
		"no escalation":  {at(c, "securityContext", "allowPrivilegeEscalation"), false},
		"liveness":       {at(c, "livenessProbe", "httpGet", "path"), "/health"},
		"readiness":      {at(c, "readinessProbe", "httpGet", "path"), "/ready"},
		"health env":     {at(c, "env", 1, "name"), "PENTYM_AGENT__HEALTH_LISTEN"},
		"health address": {at(c, "env", 1, "value"), "$(POD_IP):9187"},
		"max surge":      {at(d, "spec", "strategy", "rollingUpdate", "maxSurge"), 0},
		"image":          {at(c, "image"), releasedImage(t) + ":1"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", name, tc.got, tc.want)
		}
	}
}

// releasedImage is the image the release workflow publishes, so the
// example cannot name one that does not exist.
func releasedImage(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf map[string]any
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	image, ok := at(wf, "jobs", "publish", "env", "IMAGE").(string)
	if !ok || image == "" {
		t.Fatal("release.yml: jobs.publish.env.IMAGE not found")
	}
	return image
}

// TestManifestConfigs: the configs in the ConfigMaps are valid pentym
// configs, and the Secret holds a key for every env: reference they make.
func TestManifestConfigs(t *testing.T) {
	for _, tc := range []struct {
		name               string
		configMap, secrets []string
		// linuxPaths: the config holds Linux paths, which only a Linux or
		// macOS pentym reads as absolute.
		linuxPaths bool
	}{
		{"example", []string{"kubernetes", "configmap.yaml"}, []string{"kubernetes", "secret.yaml"}, false},
		{"failover test", []string{"kubernetes-test", "config-patch.yaml"}, []string{"kubernetes-test", "secret-patch.yaml"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.linuxPaths && runtime.GOOS == "windows" {
				t.Skip("the config holds Linux paths; the Linux and macOS runs check it")
			}
			text, _ := at(readManifests(t, tc.configMap...)[0], "data", "config.yaml").(string)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Load(path, nil); err != nil {
				t.Fatalf("the config does not load: %v\n%s", err, text)
			}
			keys, _ := at(readManifests(t, tc.secrets...)[0], "stringData").(map[string]any)
			for _, line := range strings.Split(text, "\n") {
				_, ref, ok := strings.Cut(line, "env:")
				if ok {
					if _, have := keys[strings.TrimSpace(ref)]; !have {
						t.Errorf("the config refers to env:%s, which the Secret lacks", strings.TrimSpace(ref))
					}
				}
			}
		})
	}
}

// TestFailoverOverlay: the kind overlay uses the locally built image and a
// shared repository.
func TestFailoverOverlay(t *testing.T) {
	d := readManifests(t, "kubernetes-test", "deployment-patch.yaml")[0]
	c := at(d, "spec", "template", "spec", "containers", 0)
	if at(c, "image") != "pentym:ci" || at(c, "imagePullPolicy") != "Never" || at(c, "volumeMounts", 0, "mountPath") != "/repo" {
		t.Errorf("deployment patch: %v", c)
	}
	// A sibling of the example, not inside it: kustomize refuses an
	// overlay inside the directory it builds on.
	k := readManifests(t, "kubernetes-test", "kustomization.yaml")[0]
	if at(k, "resources", 0) != "../kubernetes" {
		t.Errorf("the overlay does not build on the example: %v", k)
	}
}
