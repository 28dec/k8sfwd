package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	hostsFilePath = "/etc/hosts"
	// cleanup matches this prefix only, so even a hand-mangled line gets purged
	hostsTagPrefix = "# k8sfwd"
	hostsTag       = "# k8sfwd - delete me if you want"
)

// hostsFileManager owns every tagged line in /etc/hosts. All writes are
// full rewrites: untouched lines kept byte-identical, our tagged lines
// regenerated from the entries map, written atomically (temp file + rename).
type hostsFileManager struct {
	mu      sync.Mutex
	entries map[string][]string // loopback IP -> hostnames
}

var globalHosts = &hostsFileManager{entries: map[string][]string{}}

func (h *hostsFileManager) Set(ip string, hostnames []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries[ip] = hostnames
	return h.rewrite()
}

func (h *hostsFileManager) Remove(ip string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.entries, ip)
	return h.rewrite()
}

// PurgeAll drops every tagged line, including stale ones from a previous
// crashed run. Called at startup and on exit.
func (h *hostsFileManager) PurgeAll() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = map[string][]string{}
	return h.rewrite()
}

func (h *hostsFileManager) rewrite() error {
	raw, err := os.ReadFile(hostsFilePath)
	if err != nil {
		return fmt.Errorf("reading %s: %w", hostsFilePath, err)
	}

	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, hostsTagPrefix) {
			continue
		}
		kept = append(kept, line)
	}
	// drop trailing blank lines so repeated rewrites don't grow the file
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}

	ips := make([]string, 0, len(h.entries))
	for ip := range h.entries {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	for _, ip := range ips {
		kept = append(kept, fmt.Sprintf("%s\t%s\t%s", ip, strings.Join(h.entries[ip], " "), hostsTag))
	}
	content := strings.Join(kept, "\n") + "\n"

	// atomic: temp file in the same directory, fsync, rename over
	tmpFile, err := os.CreateTemp(filepath.Dir(hostsFilePath), ".k8sfwd-hosts-*")
	if err != nil {
		return fmt.Errorf("creating temp hosts file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath) // no-op after successful rename
	if _, err := tmpFile.WriteString(content); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, hostsFilePath)
}
