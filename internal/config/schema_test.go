package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/utkuozdemir/kapi/internal/config"
)

//go:generate env UPDATE_SCHEMA=1 go test -count=1 -run ^TestSchema$ .

const (
	schemaFile = "../../docs/config.schema.json"
	idPattern  = "^[a-z0-9]+(_[a-z0-9]+)*$"
)

var modelKinds = []any{
	config.ModelKindChat, config.ModelKindEmbedding, config.ModelKindImage,
	config.ModelKindAudio, config.ModelKindRerank, config.ModelKindDecision,
}

// schemaEnums contains the allowed values of the keys which do not accept every string. "*" is any ID.
var schemaEnums = map[string][]any{
	"trusted_auto_provision": {
		config.TrustedAutoProvisionDisabled, config.TrustedAutoProvisionAllow, config.TrustedAutoProvisionPaused,
	},
	"mcp.role":                     {config.MCPRoleViewer, config.MCPRoleOperator, config.MCPRoleAdmin},
	"policy.default_member_access": {config.MemberAccessAllow, config.MemberAccessDeny},
	"users.*.role":                 {config.RoleAdmin, config.RoleMember},
	"upstreams.*.type": {
		"omlx", "ollama", "lmstudio", "llamacpp", "vllm", "sglang", "generic",
		"openrouter", "openai", "anthropic", "google",
	},
	"upstreams.*.default_member_access": {config.MemberAccessAllow, config.MemberAccessDeny},
	"upstreams.*.default_model_kind":    modelKinds,
	"models.*.kind":                     modelKinds,
	"clients.*.model_kinds":             modelKinds,
}

// TestSchema checks that the JSON Schema for editors fits the config structs. "task generate" updates the file.
func TestSchema(t *testing.T) {
	schema := schemaOf(t, reflect.TypeFor[config.Config](), "")
	schema.Schema = "http://json-schema.org/draft-07/schema#"
	schema.Title = "Configuration of kapi"
	schema.Description = "https://github.com/utkuozdemir/kapi/blob/main/docs/CONFIGURE.md"

	want, err := json.MarshalIndent(schema, "", "  ")
	require.NoError(t, err)
	want = append(want, '\n')

	if os.Getenv("UPDATE_SCHEMA") != "" {
		require.NoError(t, os.WriteFile(schemaFile, want, 0o644)) //nolint:gosec // a file of the documentation
	}

	got, err := os.ReadFile(schemaFile)
	require.NoError(t, err)
	require.Equal(t, string(want), string(got), "run: task generate")
}

func TestSchemaAcceptsExamples(t *testing.T) {
	raw, err := os.ReadFile(schemaFile)
	require.NoError(t, err)

	var schema jsonschema.Schema
	require.NoError(t, json.Unmarshal(raw, &schema))

	resolved, err := schema.Resolve(nil)
	require.NoError(t, err)

	files, err := filepath.Glob("../../examples/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			require.NoError(t, err)

			var values map[string]any
			require.NoError(t, yaml.Unmarshal(raw, &values))

			if filepath.Base(file) == "helm-values.yaml" {
				values, _ = values["config"].(map[string]any)
			}

			require.NotEmpty(t, values)
			require.NoError(t, resolved.Validate(values))
		})
	}

	for name, values := range map[string]map[string]any{
		"unknown key":       {"upstream": map[string]any{"url": "http://127.0.0.1:8000"}},
		"unknown value":     {"users": map[string]any{"alice": map[string]any{"role": "owner"}}},
		"number as time":    {"storage": map[string]any{"retention": 30}},
		"invalid ID":        {"pools": map[string]any{"my-mac": map[string]any{}}},
		"model without ID":  {"models": map[string]any{"qwen3": map[string]any{}}},
		"unknown model key": {"models": map[string]any{"mac/qwen3": map[string]any{"upstream": "mac"}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, resolved.Validate(values))
		})
	}
}

// schemaOf returns the schema of a config type. No key is required, because kapi merges several files.
func schemaOf(t *testing.T, typ reflect.Type, path string) *jsonschema.Schema {
	t.Helper()

	switch typ {
	case reflect.TypeFor[time.Duration]():
		return &jsonschema.Schema{
			Type:      "string",
			MinLength: new(1),
			Pattern:   `^([0-9]+d)?([0-9.]+(ns|us|µs|ms|s|m|h))*$`,
		}
	case reflect.TypeFor[config.ByteSize]():
		return &jsonschema.Schema{Types: []string{"string", "integer"}}
	}

	switch typ.Kind() { //nolint:exhaustive // the default case fails for the others
	case reflect.Pointer:
		return schemaOf(t, typ.Elem(), path)
	case reflect.Struct:
		schema := &jsonschema.Schema{
			Type:                 "object",
			Properties:           map[string]*jsonschema.Schema{},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		}
		for field := range typ.Fields() {
			key := field.Tag.Get("koanf")
			require.NotEmpty(t, key, "%s.%s has no koanf tag", typ, field.Name)
			schema.Properties[key] = schemaOf(t, field.Type, strings.TrimPrefix(path+"."+key, "."))
			schema.PropertyOrder = append(schema.PropertyOrder, key)
		}

		return schema
	case reflect.Map:
		pattern := idPattern
		if path == "models" {
			pattern = "^[a-z0-9]+(_[a-z0-9]+)*/.+$"
		}

		return &jsonschema.Schema{
			Type:                 "object",
			PropertyNames:        &jsonschema.Schema{Pattern: pattern},
			AdditionalProperties: schemaOf(t, typ.Elem(), path+".*"),
		}
	case reflect.Slice:
		return &jsonschema.Schema{Type: "array", Items: schemaOf(t, typ.Elem(), path)}
	case reflect.String:
		return &jsonschema.Schema{Type: "string", Enum: schemaEnums[path]}
	case reflect.Bool:
		return &jsonschema.Schema{Type: "boolean"}
	case reflect.Int, reflect.Int64:
		return &jsonschema.Schema{Type: "integer"}
	default:
		require.Fail(t, "config type without a schema", "%s: %s", path, typ)

		return nil
	}
}
