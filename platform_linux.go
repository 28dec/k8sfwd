//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

const hostsFilePath = "/etc/hosts"

func checkPrivilege() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("k8sfwd needs root to edit /etc/hosts and add loopback aliases.\nrun: sudo k8sfwd")
	}
	return nil
}

// Linux routes all of 127/8 natively — no aliases needed.
func platformAddAlias(_ string) error   { return nil }
func platformRemoveAlias(_ string) error { return nil }
func platformSweepStrayAliases() ([]string, error) { return nil, nil }

func platformSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM}
}
