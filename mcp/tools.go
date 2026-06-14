package main

import (
	"archive/tar"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"

	"github.com/nektos/act/pkg/model"
	"github.com/nektos/act/pkg/runner"
	"gopkg.in/yaml.v3"
)

type ToolInput struct {
	Type        string `yaml:"type"`
	Description string `yaml:"description"`
	Default     any    `yaml:"default"`
	Required    *bool  `yaml:"required"`
	Env         bool   `yaml:"env"`
}

type ToolConfig struct {
	Name               string               `yaml:"name"`
	Uses               string               `yaml:"uses"`
	Platform           string               `yaml:"platform"`
	Image              string               `yaml:"image"`
	Description        string               `yaml:"description"`
	UseHostGithubToken bool                 `yaml:"use_host_github_token"`
	Passthrough        bool                 `yaml:"passthrough"`
	Inputs             map[string]ToolInput `yaml:"inputs"`
	With               map[string]string    `yaml:"with"`
	Env                map[string]string    `yaml:"env"`
}

type remoteAction struct {
	Org  string
	Repo string
	Path string
	Ref  string
	URL  string
}

func parseRemoteAction(action string) *remoteAction {
	r := regexp.MustCompile(`^([^/@]+)/([^/@]+)(/([^@]*))?(@(.*))?$`)
	matches := r.FindStringSubmatch(action)
	if len(matches) < 7 || matches[6] == "" {
		return nil
	}
	return &remoteAction{
		Org:  matches[1],
		Repo: matches[2],
		Path: matches[4],
		Ref:  matches[6],
		URL:  "https://github.com",
	}
}

// loadPreconfiguredTools scans and loads yaml config files
func loadPreconfiguredTools(toolsDir string) ([]ToolConfig, error) {
	var configs []ToolConfig
	matches, err := filepath.Glob(filepath.Join(toolsDir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	ymlMatches, err := filepath.Glob(filepath.Join(toolsDir, "*.yml"))
	if err == nil {
		matches = append(matches, ymlMatches...)
	}

	for _, match := range matches {
		data, err := os.ReadFile(match)
		if err != nil {
			log.Printf("Failed to read tool config %s: %v", match, err)
			continue
		}
		var cfg ToolConfig
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			log.Printf("Failed to unmarshal tool config %s: %v", match, err)
			continue
		}
		// Apply defaults
		if cfg.Platform == "" {
			cfg.Platform = "ubuntu-latest"
		}
		if cfg.Image == "" {
			cfg.Image = "-self-hosted"
		}
		if cfg.Inputs == nil {
			cfg.Inputs = make(map[string]ToolInput)
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

// resolveActionMetadata fetches action.yml metadata via act's ActionCache
func resolveActionMetadata(ctx context.Context, uses string, cacheDir string, token string) (*model.Action, error) {
	ra := parseRemoteAction(uses)
	if ra == nil {
		return nil, fmt.Errorf("invalid uses string format: %s", uses)
	}

	cache := &runner.GoGitActionCache{}

	subCacheDir := fmt.Sprintf("%s/%s", ra.Org, ra.Repo)
	repoURL := ra.URL + "/" + subCacheDir
	resolvedSha, err := cache.Fetch(ctx, filepath.Join(cacheDir, subCacheDir), repoURL, ra.Ref, token)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch action %s: %w", uses, err)
	}

	spath := filepath.Join(ra.Path, "action.yml")
	tars, err := cache.GetTarArchive(ctx, filepath.Join(cacheDir, subCacheDir), resolvedSha, spath)
	if err != nil {
		spath = filepath.Join(ra.Path, "action.yaml")
		tars, err = cache.GetTarArchive(ctx, filepath.Join(cacheDir, subCacheDir), resolvedSha, spath)
		if err != nil {
			return nil, fmt.Errorf("failed to find action.yml or action.yaml in cache for %s: %w", uses, err)
		}
	}
	defer tars.Close()

	treader := tar.NewReader(tars)
	_, err = treader.Next()
	if err != nil {
		return nil, fmt.Errorf("failed to read tar entry for action metadata: %w", err)
	}

	return model.ReadAction(treader)
}
