package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type localConfig struct {
	Server string `json:"server"`
}

func configPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "pmc", "config.json"), nil
}

func readLocalConfig() (localConfig, error) {
	var config localConfig
	path, err := configPath()
	if err != nil {
		return config, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return config, err
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("read %s: %w", path, err)
	}
	return config, nil
}

func writeLocalConfig(server string) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(localConfig{Server: server}); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func connect(flag string) (client, *failure) {
	address := flag
	injected := os.Getenv("PMC_SERVER")
	if address == "" {
		address = injected
	}
	if address == "" {
		config, err := readLocalConfig()
		if err != nil {
			return client{}, invalid("invalid_config", err.Error())
		}
		address = config.Server
	}
	if address == "" {
		address = defaultServer
	}
	base, err := normalizeServer(address)
	if err != nil {
		return client{}, invalid("invalid_server", err.Error())
	}

	result := client{base: base}
	machineBase, machineErr := normalizeServer(injected)
	if injected == "" || (machineErr == nil && machineBase == base) {
		result.token = os.Getenv("PMC_API_TOKEN")
	}
	if machineErr == nil && machineBase == base {
		result.execution = os.Getenv("PMC_EXECUTION_CONTEXT")
	}
	return result, nil
}
