package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/utkuozdemir/kapi/internal/config"
)

// TestExamplesLoad loads every config in examples/ and checks the pools with their upstreams.
func TestExamplesLoad(t *testing.T) {
	dir := filepath.Join("..", "..", "examples")

	for _, tt := range []struct {
		files    []string
		env      map[string]string
		pools    map[string][]string
		defaults []string
	}{
		{
			files:    []string{"minimal.yaml"},
			env:      map[string]string{"KAPI_CLIENTS__ALICE_LAPTOP__KEY": "k1", "KAPI_CLIENTS__BOB_LAPTOP__KEY": "k2"},
			pools:    map[string][]string{"mac": {"mac"}},
			defaults: []string{"mac"},
		},
		{
			files:    []string{"single-host.yaml", "secrets.yaml"},
			pools:    map[string][]string{"workstation": {"workstation"}},
			defaults: []string{"workstation"},
		},
		{
			files: []string{"single-host.yaml"},
			env: map[string]string{
				"KAPI_CLIENTS__ALICE_CLI__KEY":   "k1",
				"KAPI_CLIENTS__ALICE_WEBUI__KEY": "k2",
				"KAPI_CLIENTS__BOB_DEFAULT__KEY": "k3",
			},
			pools:    map[string][]string{"workstation": {"workstation"}},
			defaults: []string{"workstation"},
		},
		{
			files:    []string{"trusted-header.yaml"},
			pools:    map[string][]string{"mac": {"mac"}},
			defaults: []string{"mac"},
		},
		{
			files:    []string{"two-upstreams.yaml"},
			pools:    map[string][]string{"mac": {"mac", "mac_images"}},
			defaults: []string{"mac", "mac_images"},
		},
		{
			files:    []string{"two-machines.yaml"},
			pools:    map[string][]string{"desktop": {"desktop"}, "mac": {"mac"}},
			defaults: []string{"mac", "desktop"},
		},
		{
			files:    []string{"two-gpus.yaml"},
			pools:    map[string][]string{"gpu0": {"gpu0"}, "gpu1": {"gpu1"}},
			defaults: []string{"gpu0", "gpu1"},
		},
		{
			files:    []string{"with-provider.yaml"},
			env:      map[string]string{"KAPI_UPSTREAMS__OPENROUTER__API_KEY": "k-remote"},
			pools:    map[string][]string{"home": {"home"}, "openrouter": {"openrouter"}},
			defaults: []string{"home"},
		},
		{
			files:    []string{"helm-values.yaml"},
			env:      map[string]string{"KAPI_CLIENTS__ALICE_CLI__KEY": "k1", "KAPI_CLIENTS__BOB_DEFAULT__KEY": "k2"},
			pools:    map[string][]string{"gpu_box": {"gpu_box"}},
			defaults: []string{"gpu_box"},
		},
	} {
		t.Run(tt.files[0], func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			paths := make([]string, 0, len(tt.files))
			for _, file := range tt.files {
				path := filepath.Join(dir, file)
				if file == "helm-values.yaml" {
					path = helmConfig(t, path)
				}
				paths = append(paths, path)
			}

			cfg, err := config.Load(paths, nil)
			require.NoError(t, err)

			pools := make(map[string][]string)
			for _, p := range cfg.ResolvedPools() {
				pools[p.ID] = p.Upstreams
			}
			require.Equal(t, tt.pools, pools)
			require.Equal(t, tt.defaults, cfg.DefaultUpstreams)
		})
	}
}

// helmConfig writes the config from the values of the Helm chart to a file.
func helmConfig(t *testing.T, valuesPath string) string {
	t.Helper()

	raw, err := os.ReadFile(valuesPath)
	require.NoError(t, err)

	var values struct {
		Config map[string]any `yaml:"config"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &values))

	cfgYAML, err := yaml.Marshal(values.Config)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, cfgYAML, 0o600))

	return path
}
