// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v3"
)

var (
	metricRE = regexp.MustCompile(`pentym_[a-z_]+`)
	fqNameRE = regexp.MustCompile(`fqName: "([a-z_]+)"`)
)

// declared returns the names of every metric NewMetrics declares.
func declared(t *testing.T) []string {
	t.Helper()
	m := NewMetrics()
	var names []string
	v := reflect.ValueOf(m).Elem()
	for i := range v.NumField() {
		if !v.Type().Field(i).IsExported() {
			continue
		}
		c, ok := v.Field(i).Interface().(prometheus.Collector)
		if !ok {
			continue
		}
		ch := make(chan *prometheus.Desc, 4)
		c.Describe(ch)
		close(ch)
		for d := range ch {
			if sm := fqNameRE.FindStringSubmatch(d.String()); sm != nil {
				names = append(names, sm[1])
			}
		}
	}
	return names
}

// used returns the metrics an expression names, without the histogram
// suffixes.
func used(expr string) []string {
	var out []string
	for _, n := range metricRE.FindAllString(expr, -1) {
		for _, suf := range []string{"_bucket", "_count", "_sum"} {
			n = strings.TrimSuffix(n, suf)
		}
		out = append(out, n)
	}
	return out
}

func readDeploy(t *testing.T, parts ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "deploy"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestGrafanaDashboard: the dashboard is valid JSON, queries only metrics
// pentym exports, and shows every one of them.
func TestGrafanaDashboard(t *testing.T) {
	names := declared(t)
	if len(names) != 15 {
		t.Fatalf("%d metrics declared, want the 15 of PRD 7.13: %v", len(names), names)
	}
	var dash struct {
		Title  string `json:"title"`
		Panels []struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(readDeploy(t, "grafana", "pentymento.json"), &dash); err != nil {
		t.Fatalf("the dashboard is not valid JSON: %v", err)
	}
	shown := map[string]bool{}
	for _, p := range dash.Panels {
		if p.Type != "row" && len(p.Targets) == 0 {
			t.Errorf("panel %q has no query", p.Title)
		}
		for _, q := range p.Targets {
			for _, n := range used(q.Expr) {
				if !slices.Contains(names, n) {
					t.Errorf("panel %q queries %s, which pentym does not export", p.Title, n)
				}
				shown[n] = true
			}
		}
	}
	for _, n := range names {
		if !shown[n] {
			t.Errorf("no panel shows %s", n)
		}
	}
}

// TestAlertRules: the example rules are valid, use only exported metrics,
// and each has a severity, a summary and a description with the next
// step.
func TestAlertRules(t *testing.T) {
	names := declared(t)
	var file struct {
		Groups []struct {
			Name  string `yaml:"name"`
			Rules []struct {
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				For         string            `yaml:"for"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(readDeploy(t, "prometheus", "pentymento-alerts.yml"))))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("the alert rules are not valid: %v", err)
	}
	var alerts []string
	for _, g := range file.Groups {
		for _, r := range g.Rules {
			alerts = append(alerts, r.Alert)
			if r.Expr == "" || r.Annotations["summary"] == "" || !strings.Contains(r.Annotations["description"], "pentym ") {
				t.Errorf("rule %s is incomplete: %+v", r.Alert, r)
			}
			if s := r.Labels["severity"]; s != "critical" && s != "warning" {
				t.Errorf("rule %s has severity %q", r.Alert, s)
			}
			for _, n := range used(r.Expr) {
				if !slices.Contains(names, n) {
					t.Errorf("rule %s uses %s, which pentym does not export", r.Alert, n)
				}
			}
		}
	}
	// The critical notifications that metrics can see.
	for _, want := range []string{"PentymCaptureLagCritical", "PentymSlotRetainedWALCritical", "PentymOplogWindowShort",
		"PentymBackupOverdue", "PentymVerifyFailed", "PentymDestructiveEvent", "PentymCaptureFailing"} {
		if !slices.Contains(alerts, want) {
			t.Errorf("no rule %s", want)
		}
	}
}
