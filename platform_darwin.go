//go:build darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const hostsFilePath = "/etc/hosts"

func checkPrivilege() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("k8sfwd needs root to edit /etc/hosts and add loopback aliases.\nrun: sudo k8sfwd")
	}
	return nil
}

func platformAddAlias(ip string) error {
	if out, err := exec.Command("ifconfig", "lo0", "alias", ip, "up").CombinedOutput(); err != nil {
		return fmt.Errorf("ifconfig lo0 alias %s: %v: %s", ip, err, out)
	}
	return nil
}

func platformRemoveAlias(ip string) error {
	return exec.Command("ifconfig", "lo0", "-alias", ip).Run()
}

func platformSweepStrayAliases() ([]string, error) {
	out, err := exec.Command("ifconfig", "lo0").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("cannot read lo0: %v", err)
	}
	var removed []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[0] == "inet" && strings.HasPrefix(fields[1], "127.1.") {
			if exec.Command("ifconfig", "lo0", "-alias", fields[1]).Run() == nil {
				removed = append(removed, fields[1])
			}
		}
	}
	return removed, nil
}

func platformSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM}
}
