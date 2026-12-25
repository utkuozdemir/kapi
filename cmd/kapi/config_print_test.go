package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/utkuozdemir/kapi/api"
)

func TestRunConfigPrintLayeringAndRedaction(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.yaml")
	overridePath := filepath.Join(dir, "override.yaml")

	baseYAML := `
proxy_listen: ":8080"
admin_listen: ":9090"
trusted_proxy_listen: ":8081"
trusted_header: "X-Auth-User"
trusted_name_header: "X-Auth-Name"
trusted_auto_provision: "paused"
mcp:
  role: "viewer"
upstreams:
  primary:
    url: "http://alice:hunter2@127.0.0.1:8000/v1"
    api_key: "sk-upstream-secret"
  images:
    url: "http://bob:topsecret@127.0.0.1:8001/v1"
    api_key: "sk-image-secret"
models:
  primary/m:
    url: "http://link:linkpass@example.com/m?tab=a"
    scores:
      overall: 5
      url: "http://link:scorepass@example.com/s"
ui:
  proxy_url: "http://uiuser:uipass@127.0.0.1:8080"
  dashboard_url: "http://dashuser:dashpass@127.0.0.1:3000?orgId=2"
  model_url_template: "https://example.com/models/{id}?tab=overview"
policy:
  max_user_api_keys: 5
  budgets:
    five_hour:
      window: "5h"
      max_active_time: "45m"
users:
  admin:
    name: "Admin"
    role: "admin"
clients:
  admin_cli:
    user: "admin"
    key: "sk-client-secret"
`
	overrideYAML := `
policy:
  default_member_access: "allow"
`
	if err := os.WriteFile(basePath, []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overridePath, []byte(overrideYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("KAPI_ADMIN_LISTEN", "127.0.0.1:9191")

	var stdout, stderr bytes.Buffer
	code := runConfigCommand(
		[]string{"print", "--config", basePath, "--config", overridePath, "--proxy-listen", "127.0.0.1:8181"},
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}

	out := stdout.String()
	for _, secret := range []string{
		"sk-upstream-secret",
		"sk-image-secret",
		"sk-client-secret",
		"hunter2",
		"topsecret",
		"linkpass",
		"scorepass",
		"uipass",
		"dashpass",
		"uiuser",
		"dashuser",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("output leaked %q:\n%s", secret, out)
		}
	}

	var summary api.ConfigSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}

	if summary.ProxyListen != "127.0.0.1:8181" {
		t.Fatalf("proxy_listen = %q, want flag override", summary.ProxyListen)
	}
	if summary.AdminListen != "127.0.0.1:9191" {
		t.Fatalf("admin_listen = %q, want env override", summary.AdminListen)
	}
	if summary.Policy.DefaultMemberAccess != "allow" {
		t.Fatalf("default_member_access = %q, want allow", summary.Policy.DefaultMemberAccess)
	}
	if summary.TrustedAutoProvision == nil || *summary.TrustedAutoProvision != "paused" {
		t.Fatalf("trusted_auto_provision = %v, want paused", summary.TrustedAutoProvision)
	}
	if summary.TrustedNameHeader == nil || *summary.TrustedNameHeader != "X-Auth-Name" {
		t.Fatalf("trusted_name_header = %v, want X-Auth-Name", summary.TrustedNameHeader)
	}
	if summary.Mcp == nil || summary.Mcp.Role != "viewer" {
		t.Fatalf("mcp = %v, want viewer", summary.Mcp)
	}
	if len(summary.Upstreams) != 2 || summary.Upstreams[1].Id != "primary" || summary.Upstreams[1].Pool != "primary" {
		t.Fatalf("upstreams = %+v, want images and primary in their own pools", summary.Upstreams)
	}
	if summary.Policy.MaxUserApiKeys == nil || *summary.Policy.MaxUserApiKeys != 5 {
		t.Fatalf("max_user_api_keys = %v, want 5", summary.Policy.MaxUserApiKeys)
	}
	if summary.Policy.Budgets == nil || (*summary.Policy.Budgets)["five_hour"].MaxActiveTime != "45m0s" {
		t.Fatalf("budgets = %v", summary.Policy.Budgets)
	}
	if summary.Ui.DashboardUrl == nil || !strings.Contains(*summary.Ui.DashboardUrl, "orgId=2") {
		t.Fatalf("dashboard_url lost query parameter: %v", summary.Ui.DashboardUrl)
	}
	if summary.Ui.ModelUrlTemplate == nil || !strings.Contains(*summary.Ui.ModelUrlTemplate, "tab=overview") {
		t.Fatalf("model_url_template lost query parameter: %v", summary.Ui.ModelUrlTemplate)
	}
}

func TestRunConfigCommandErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runConfigCommand(nil, &stdout, &stderr); code != 2 {
		t.Fatalf("missing subcommand code = %d, want 2", code)
	}
	if code := runConfigCommand([]string{"unknown"}, &stdout, &stderr); code != 2 {
		t.Fatalf("unknown subcommand code = %d, want 2", code)
	}
	if code := runConfigCommand([]string{"print", "--nope"}, &stdout, &stderr); code != 2 {
		t.Fatalf("bad flag code = %d, want 2", code)
	}
	if code := runConfigCommand([]string{"print", "extra"}, &stdout, &stderr); code != 2 {
		t.Fatalf("extra arg code = %d, want 2", code)
	}
	if code := runConfigCommand(
		[]string{"print", "--config", filepath.Join(t.TempDir(), "missing.yaml")},
		&stdout,
		&stderr,
	); code != 1 {
		t.Fatalf("missing config code = %d, want 1", code)
	}
}
