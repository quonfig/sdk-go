package quonfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// workspaceSubdirectories lists the subdirs under a datadir workspace whose
// JSON files are Quonfig Configs.
//
// schemas/ is intentionally excluded: those files are raw JSON Schema documents,
// not Configs, and SDKs do not consume them. Including them caused empty-Key
// stub rows in the in-memory store. Mirrors api-delivery (qfg-uzsl).
//
// secrets/ MUST stay last (qf1 spec 13.7): the store is a map by key and the
// last write wins, so a secret shadows a same-key document left in configs/
// during the move to qf1.
var workspaceSubdirectories = []string{
	"configs",
	"feature-flags",
	"segments",
	"log-levels",
	secretsSubdirectory,
}

// secretsSubdirectory holds qf1 secrets. Every document loaded from it is a
// secret, whatever its "type" field says. A document in another directory
// whose "type" is "secret" is treated as a secret too (the resolver keys on
// the type); qfg-verify rejects such a file, because a document's type must
// match its directory.
const secretsSubdirectory = "secrets"

type workspaceConfig struct {
	ID              string        `json:"id"`
	ProjectID       string        `json:"projectId,omitempty"`
	Key             string        `json:"key"`
	Type            ConfigType    `json:"type"`
	ValueType       ValueType     `json:"valueType"`
	SendToClientSDK bool          `json:"sendToClientSdk"`
	Default         RuleSet       `json:"default"`
	Environments    []Environment `json:"environments,omitempty"`
}

func (c *workspaceConfig) FindEnvironment(envID string) *Environment {
	for i := range c.Environments {
		if c.Environments[i].ID == envID {
			return &c.Environments[i]
		}
	}
	return nil
}

// loadWorkspaceEnvelope builds an envelope from a workspace directory. Files
// that fail to read or parse are left out of the envelope and reported in
// skipped; the caller decides whether a partial envelope is acceptable.
func loadWorkspaceEnvelope(dir, environmentOverride string) (envelope *ConfigEnvelope, skipped error, err error) {
	configs, skipped, err := loadWorkspaceConfigs(dir)
	if err != nil {
		return nil, nil, err
	}

	environment, err := resolveWorkspaceEnvironment(dir, environmentOverride, configs)
	if err != nil {
		return nil, nil, err
	}

	responses := make([]ConfigResponse, 0, len(configs))
	for i := range configs {
		cfg := configs[i]
		responses = append(responses, ConfigResponse{
			ID:              cfg.ID,
			Key:             cfg.Key,
			Type:            cfg.Type,
			ValueType:       cfg.ValueType,
			SendToClientSDK: effectiveSendToClientSdk(cfg.Type, cfg.SendToClientSDK),
			Default:         cfg.Default,
			Environment:     cfg.FindEnvironment(environment),
		})
	}

	return &ConfigEnvelope{
		Configs: responses,
		Meta: Meta{
			Version:     "local",
			Environment: environment,
			WorkspaceID: filepath.Base(filepath.Clean(dir)),
		},
	}, skipped, nil
}

func loadWorkspaceConfigs(dir string) ([]workspaceConfig, error, error) {
	var configs []workspaceConfig
	var errs []error

	for _, subdir := range workspaceSubdirectories {
		path := filepath.Join(dir, subdir)
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, fmt.Errorf("stat %s: %w", path, err)
		}
		if !info.IsDir() {
			continue
		}

		err = filepath.Walk(path, func(filePath string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if info.IsDir() {
				if name := info.Name(); strings.HasPrefix(name, ".") && name != "." {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(info.Name(), ".") || filepath.Ext(info.Name()) != ".json" {
				return nil
			}

			cfg, err := loadWorkspaceConfigFile(filePath)
			if err != nil {
				errs = append(errs, fmt.Errorf("parse %s: %w", filePath, err))
				return nil
			}
			if subdir == secretsSubdirectory {
				cfg.Type = ConfigTypeSecret
			}
			configs = append(configs, *cfg)
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("walk %s: %w", path, err))
		}
	}

	if len(configs) == 0 && len(errs) > 0 {
		return nil, nil, fmt.Errorf("failed to load any workspace configs: %w", errors.Join(errs...))
	}

	return configs, errors.Join(errs...), nil
}

func loadWorkspaceConfigFile(path string) (*workspaceConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}

	var cfg workspaceConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("unmarshal: %w", err)
	}

	// Defense-in-depth: a zero-valued Key means we unmarshalled something that
	// isn't actually a Config (e.g. a JSON Schema doc). Reject rather than
	// silently produce an empty-key stub (qfg-uzsl).
	if cfg.Key == "" {
		return nil, fmt.Errorf("config has empty key — file is not a Quonfig Config")
	}

	return &cfg, nil
}

func resolveWorkspaceEnvironment(dir, override string, configs []workspaceConfig) (string, error) {
	available := workspaceEnvironmentNames(dir, configs)
	if override != "" {
		if len(available) == 0 || slices.Contains(available, override) {
			return override, nil
		}
		return "", fmt.Errorf("environment %q not found in workspace; available environments: %s", override, strings.Join(available, ", "))
	}

	// No auto-selection: explicit environment is always required in datadir mode.
	// Set it via WithEnvironment() or the QUONFIG_ENVIRONMENT env var.
	if len(available) == 0 {
		return "", fmt.Errorf("environment required for datadir mode; set WithEnvironment() or QUONFIG_ENVIRONMENT env var")
	}
	return "", fmt.Errorf("environment required for datadir mode (available: %s); set WithEnvironment() or QUONFIG_ENVIRONMENT env var", strings.Join(available, ", "))
}

func workspaceEnvironmentNames(dir string, configs []workspaceConfig) []string {
	if names := readEnvironmentNames(filepath.Join(dir, "quonfig.json")); len(names) > 0 {
		return names
	}

	var names []string
	seen := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}

	for _, cfg := range configs {
		for _, env := range cfg.Environments {
			add(env.ID)
		}
	}

	slices.Sort(names)
	return names
}

// effectiveSendToClientSdk canonicalizes the SendToClientSDK field at the loader boundary.
// Feature flags are always sent to client SDKs regardless of what the raw JSON says
// (the field is being removed from feature_flag JSON on disk).
func effectiveSendToClientSdk(cfgType ConfigType, raw bool) bool {
	if cfgType == ConfigTypeFeatureFlag {
		return true
	}
	return raw
}

func readEnvironmentNames(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}

	var envelope struct {
		Environments []string `json:"environments"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil
	}

	slices.Sort(envelope.Environments)
	return envelope.Environments
}
