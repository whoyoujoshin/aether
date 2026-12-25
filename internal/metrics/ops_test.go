package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func TestPrometheusAlertsParse(t *testing.T) {
	path := filepath.Join(repoRoot(t), "ops", "observability", "prometheus-alerts.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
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
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("prometheus-alerts.yml: %v", err)
	}
	if len(doc.Groups) == 0 {
		t.Fatal("no alert groups")
	}
	want := map[string]bool{
		"FacilitatorSettleErrors":       false,
		"FacilitatorClaimStoreFailures": false,
		"Paywall5xxSpike":               false,
		"JobcheckdTimeouts":             false,
		"AetherOffchainServiceDown":     false,
	}
	for _, g := range doc.Groups {
		if g.Name == "" {
			t.Fatal("group with empty name")
		}
		for _, r := range g.Rules {
			if r.Alert == "" || strings.TrimSpace(r.Expr) == "" {
				t.Fatalf("rule missing alert or expr: %+v", r)
			}
			if _, ok := want[r.Alert]; ok {
				want[r.Alert] = true
			}
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("missing alert %s", name)
		}
	}
}

func TestGrafanaDashboardParses(t *testing.T) {
	path := filepath.Join(repoRoot(t), "ops", "observability", "grafana-dashboard.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var dash map[string]any
	if err := json.Unmarshal(raw, &dash); err != nil {
		t.Fatalf("grafana-dashboard.json: %v", err)
	}
	if dash["title"] == nil || dash["title"] == "" {
		t.Fatal("dashboard has no title")
	}
	panels, ok := dash["panels"].([]any)
	if !ok || len(panels) < 4 {
		t.Fatalf("dashboard needs panels covering the services, got %T %d", dash["panels"], len(panels))
	}
	text := string(raw)
	for _, needle := range []string{
		"aether_facilitator_",
		"aether_paywall_",
		"x402gateway_",
		"aether_jobcheckd_",
		"aether_arbiter_",
	} {
		if !strings.Contains(text, needle) {
			t.Errorf("dashboard does not mention %s", needle)
		}
	}
}

func TestSystemdUnitsAreHardened(t *testing.T) {
	dir := filepath.Join(repoRoot(t), "ops", "observability", "systemd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 5 {
		t.Fatalf("expected unit templates for the five services, got %d", len(entries))
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".service") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, want := range []string{
			"NoNewPrivileges=true",
			"ProtectSystem=strict",
			"--metrics-addr 127.0.0.1:",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s missing %s", e.Name(), want)
			}
		}
		if strings.Contains(text, "User=root") {
			t.Errorf("%s runs as root", e.Name())
		}
		if !strings.Contains(text, "User=") {
			t.Errorf("%s has no User=", e.Name())
		}
	}
}
