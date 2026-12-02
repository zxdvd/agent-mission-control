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
	dshDeepSeekProvider   = "deepseek-official"
)

type dshSelection struct {
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
	Effort   string `json:"reasoningEffort,omitempty" yaml:"reasoningEffort"`
}

type dshProviderConfig struct {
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
	current, provider, err := readDSHProfile(ctx, harness, cwd, "")
	if err != nil {
		return nil, err
	}
	known := selection.Model == current.Model || slices.ContainsFunc(provider.Models, func(model dshCatalogModel) bool {
		return model.ID == selection.Model
	})
	if provider.Models == nil && (selection.Model == "deepseek-flash" || selection.Model == "deepseek-v4-pro") {
		known = true
	}
	if !known {
		return nil, errors.New("selected model is absent from the configured DSH catalog")
	}
	requested := dshSelection{Provider: current.Provider, Model: selection.Model, Effort: selection.Effort}
	if requested.Effort == "" {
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
	applied, providerAfter, err := readDSHProfile(ctx, harness, cwd, temp.Name())
	if err != nil {
		return nil, err
	}
	if applied.Provider != requested.Provider || applied.Model != requested.Model ||
		(requested.Effort != "" && applied.Effort != requested.Effort) ||
		(providerAfter.Thinking == "disabled" && applied.Effort != "" && applied.Effort != "off") {
		return nil, errors.New("DSH did not confirm the exact requested model and effort in its composed headless profile")
	}
	if err := validateNativeModel("dsh", applied.Model, applied.Effort); err != nil {
		return nil, errors.New("the composed DSH reasoning effort is unsupported")
	}
	return patch, nil
}

func readDSHProfile(ctx context.Context, harness, cwd, patch string) (dshSelection, dshProviderConfig, error) {
	var selection dshSelection
	var provider dshProviderConfig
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
		return selection, provider, errors.New("could not verify the installed DSH headless profile")
	}
	var rows []dshProfileEntry
	// Native config can include credentials. Retain only the projected fields
	// and never surface the dump or YAML diagnostics in a Run error.
	if err := yaml.Unmarshal(output, &rows); err != nil {
		return selection, provider, errors.New("DSH headless profile did not return a usable composed configuration")
	}
	var modelRows, providerRows int
	for _, row := range rows {
		switch {
		case row.ID == dshDefaultModelID:
			modelRows++
			if row.Name != dshDefaultModelPlugin || !row.enabled() || row.Config.Decode(&selection) != nil {
				return selection, provider, errors.New("installed DSH model selection is unsupported")
			}
		case row.Name == dshDeepSeekPlugin:
			if row.Disabled.Tag == "!!bool" && row.Disabled.Value == "true" {
				continue
			}
			providerRows++
			if !row.enabled() || (row.Config.Kind != 0 && row.Config.Decode(&provider) != nil) {
				return selection, provider, errors.New("DSH model catalog and reasoning capabilities could not be verified")
			}
		}
	}
	if modelRows != 1 || providerRows != 1 || selection.Provider != dshDeepSeekProvider || selection.Model == "" {
		return selection, provider, errors.New("explicit model selection requires the supported DSH DeepSeek API-key headless provider")
	}
	return selection, provider, nil
}
