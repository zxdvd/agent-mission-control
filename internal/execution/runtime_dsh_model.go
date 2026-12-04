package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	dshDefaultModelID     = "agent-default-model"
	dshDefaultModelPlugin = "@deepseek-ai/dsh-agent-default-model"
	dshDeepSeekPlugin     = "@deepseek-ai/dsh-llm-deepseek-api-key"
	dshPiPlugin           = "@deepseek-ai/dsh-llm-pi-ai"
	dshDeepSeekProvider   = "deepseek-official"
)

type dshSelection struct {
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
	Effort   string `json:"reasoningEffort,omitempty" yaml:"reasoningEffort"`
}

type dshProviderConfig struct {
	official bool
	Thinking string            `yaml:"thinking"`
	Models   []dshCatalogModel `yaml:"models"`
}

type dshCatalogModel struct {
	ID string `yaml:"id"`
}

type dshProfileEntry struct {
	ID       string    `yaml:"id"`
	Name     string    `yaml:"name"`
	Disabled yaml.Node `yaml:"disabled"`
	Config   yaml.Node `yaml:"config"`
}

func (e dshProfileEntry) enabled() bool {
	return e.Disabled.Kind == 0 || (e.Disabled.Tag == "!!bool" && e.Disabled.Value == "false")
}

// Headless 0.2.2-rc.5 reads agent-default-model on both first turns and
// session resumes. Verify the installed profile composes the exact selection
// before preparing its invocation. A patch targeting a missing row can be
// skipped by DSH, so a successful exit alone is insufficient.
func dshModelPatch(ctx context.Context, harness, cwd, attemptDir string, selection *ModelSelection) ([]byte, error) {
	current, providers, err := readDSHProfile(ctx, harness, cwd, "")
	if err != nil {
		return nil, err
	}
	route, err := dshModelRoute(current, providers, selection.Model)
	if err != nil {
		return nil, err
	}
	provider := providers[route]
	if !provider.official && selection.Effort != "" {
		return nil, errors.New("explicit reasoning effort is not supported for configured DSH pi-ai routes")
	}
	requested := dshSelection{Provider: route, Model: selection.Model, Effort: selection.Effort}
	if requested.Effort == "" && route == current.Provider && (provider.official || requested.Model == current.Model) {
		// A Cordis overlay replaces this row's entire config. Preserve an
		// operator's existing effort when the dispatch selected only a model.
		requested.Effort = current.Effort
		if err := validateNativeModel("dsh", requested.Model, requested.Effort); err != nil {
			return nil, errors.New("the configured DSH default reasoning effort is unsupported")
		}
	}
	if provider.Thinking == "disabled" && requested.Effort != "" && requested.Effort != "off" {
		return nil, errors.New("the configured DSH provider permits only off reasoning effort")
	}
	patch, err := json.Marshal([]struct {
		ID     string       `json:"id"`
		Name   string       `json:"name"`
		Config dshSelection `json:"config"`
	}{{dshDefaultModelID, dshDefaultModelPlugin, requested}})
	if err != nil {
		return nil, err
	}
	temp, err := os.CreateTemp(attemptDir, "dsh-model-check-*.json")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(patch)
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return nil, err
	}
	applied, routesAfter, err := readDSHProfile(ctx, harness, cwd, temp.Name())
	if err != nil {
		return nil, err
	}
	confirmed, err := dshModelRoute(applied, routesAfter, requested.Model)
	if err != nil {
		return nil, err
	}
	if confirmed != route || applied.Provider != requested.Provider || applied.Model != requested.Model ||
		applied.Effort != requested.Effort ||
		(routesAfter[route].Thinking == "disabled" && applied.Effort != "" && applied.Effort != "off") {
		return nil, errors.New("DSH did not confirm the exact requested model and effort in its composed headless profile")
	}
	if err := validateNativeModel("dsh", applied.Model, applied.Effort); err != nil {
		return nil, errors.New("the composed DSH reasoning effort is unsupported")
	}
	return patch, nil
}

// A PMC preset names a model, not a provider. Never break a tie by row order.
func dshModelRoute(current dshSelection, providers map[string]dshProviderConfig, model string) (string, error) {
	var match string
	for route, provider := range providers {
		known := slices.ContainsFunc(provider.Models, func(m dshCatalogModel) bool { return m.ID == model })
		if provider.official && (current.Provider == route && current.Model == model ||
			provider.Models == nil && (model == "deepseek-flash" || model == "deepseek-v4-pro")) {
			known = true
		}
		if !known {
			continue
		}
		if match != "" || current.Model == model && current.Provider != route {
			return "", errors.New("selected model has multiple or conflicting DSH routes")
		}
		match = route
	}
	if match == "" {
		return "", errors.New("selected model is absent from the configured DSH catalog")
	}
	return match, nil
}

func readDSHProfile(ctx context.Context, harness, cwd, patch string) (dshSelection, map[string]dshProviderConfig, error) {
	var selection dshSelection
	providers := make(map[string]dshProviderConfig)
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	args := []string{"--profile", "headless"}
	if patch != "" {
		args = append(args, "--patch", patch)
	}
	cmd := exec.CommandContext(ctx, harness, append(args, "--dump-config")...)
	cmd.Dir = cwd
	output, err := cmd.Output()
	if err != nil {
		return selection, nil, errors.New("could not verify the installed DSH headless profile")
	}
	var rows []dshProfileEntry
	// Native config can include credentials. Retain only the projected fields
	// and never surface the dump or YAML diagnostics in a Run error.
	if err := yaml.Unmarshal(output, &rows); err != nil {
		return selection, nil, errors.New("DSH headless profile did not return a usable composed configuration")
	}
	var modelRows int
	for _, row := range rows {
		if row.ID == dshDefaultModelID {
			modelRows++
			if row.Name != dshDefaultModelPlugin || !row.enabled() || row.Config.Decode(&selection) != nil {
				return selection, nil, errors.New("installed DSH model selection is unsupported")
			}
			continue
		}
		if row.Name != dshDeepSeekPlugin && row.Name != dshPiPlugin {
			continue
		}
		if row.Disabled.Tag == "!!bool" && row.Disabled.Value == "true" {
			continue
		}
		if !row.enabled() {
			return selection, nil, errors.New("DSH provider enablement could not be verified")
		}
		var routes map[string]dshProviderConfig
		if row.Name == dshDeepSeekPlugin {
			provider := dshProviderConfig{official: true}
			if row.Config.Kind != 0 && row.Config.Decode(&provider) != nil {
				return selection, nil, errors.New("DSH model catalog and reasoning capabilities could not be verified")
			}
			routes = map[string]dshProviderConfig{dshDeepSeekProvider: provider}
		} else {
			var config struct {
				Providers map[string]dshProviderConfig `yaml:"providers"`
			}
			if row.Config.Kind != 0 && row.Config.Decode(&config) != nil {
				return selection, nil, errors.New("DSH pi-ai provider catalogs could not be verified")
			}
			routes = config.Providers
		}
		for name, provider := range routes {
			if _, exists := providers[name]; exists || name == "" {
				return selection, nil, errors.New("DSH provider route is unnamed or configured multiple times")
			}
			providers[name] = provider
		}
	}
	if modelRows != 1 || selection.Model == "" || selection.Provider == "" {
		return selection, nil, errors.New("DSH headless default model selection is missing or ambiguous")
	}
	return selection, providers, nil
}
