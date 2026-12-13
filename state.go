package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// SavedService is one persisted service-list entry (forward state is
// deliberately not saved — the list restores as idle).
type SavedService struct {
	Namespace string        `json:"namespace"`
	Name      string        `json:"name"`
	Kind      string        `json:"kind"`
	Ports     []servicePort `json:"ports"`
}

// AppState is persisted to the user config dir (state.json) so the welcome
// screen remembers kubeconfig paths and the main screen remembers the
// picked service list per kubeconfig.
type AppState struct {
	AddedKubeconfigPaths []string                  `json:"added_kubeconfig_paths"`
	LastUsedKubeconfig   string                    `json:"last_used_kubeconfig"`
	SavedServices        map[string][]SavedService `json:"saved_services"`
}

// persistServiceList overwrites the saved list for one kubeconfig.
func persistServiceList(kubeconfigPath string, services []SavedService) error {
	state := loadAppState()
	if state.SavedServices == nil {
		state.SavedServices = map[string][]SavedService{}
	}
	state.SavedServices[kubeconfigPath] = services
	return saveAppState(state)
}

func stateFilePath() string {
	configDir, err := os.UserConfigDir()
	if err != nil {
		homeDir, _ := os.UserHomeDir()
		configDir = filepath.Join(homeDir, ".config")
	}
	return filepath.Join(configDir, "k8sfwd", "state.json")
}

func loadAppState() AppState {
	var state AppState
	raw, err := os.ReadFile(stateFilePath())
	if err != nil {
		return state
	}
	_ = json.Unmarshal(raw, &state)
	return state
}

func saveAppState(state AppState) error {
	path := stateFilePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	// write-then-rename so a crash mid-write never corrupts the state file
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// discoverKubeconfigPaths returns every kubeconfig candidate we can find:
// the KUBECONFIG env var (kept on top, in env order), then files in ~/.kube
// (non-recursive, skipping known non-config entries) and paths the user
// added manually.
func discoverKubeconfigPaths(state AppState) []string {
	seen := map[string]bool{}
	var paths []string
	addPath := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if info, err := os.Stat(p); err != nil || info.IsDir() {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}

	for _, p := range filepath.SplitList(os.Getenv("KUBECONFIG")) {
		addPath(p)
	}
	envCount := len(paths)

	homeDir, _ := os.UserHomeDir()
	kubeDir := filepath.Join(homeDir, ".kube")
	entries, _ := os.ReadDir(kubeDir)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "cache" || name == "http-cache" || filepath.Ext(name) == ".lock" {
			continue
		}
		addPath(filepath.Join(kubeDir, name))
	}

	for _, p := range state.AddedKubeconfigPaths {
		addPath(p)
	}

	sort.Strings(paths[envCount:])
	return paths
}
