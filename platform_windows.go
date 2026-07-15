//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/windows"
)

var hostsFilePath = filepath.Join(os.Getenv("SystemRoot"), "System32", "drivers", "etc", "hosts")

var loopbackIPPattern = regexp.MustCompile(`\b(127\.1\.(?:2[7-9]|[3-9]\d|1\d{2}|2[0-4]\d|25[0-4])\.\d{1,3})\b`)

func checkPrivilege() error {
	var token windows.Token
	err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token)
	if err != nil {
		return fmt.Errorf("cannot check admin status: %w", err)
	}
	defer token.Close()
	if !token.IsElevated() {
		return fmt.Errorf("k8sfwd needs Administrator privileges to edit the hosts file and add loopback addresses.\nrun from an elevated command prompt or PowerShell")
	}
	return nil
}

// findLoopbackInterface returns the interface index string for the loopback
// adapter by scanning `netsh interface ipv4 show interfaces` output.
// Returns an error if the loopback cannot be identified — callers must
// abort rather than guess.
func findLoopbackInterface() (string, error) {
	out, err := exec.Command("netsh", "interface", "ipv4", "show", "interfaces").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("cannot list network interfaces: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "loopback") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) >= 1 {
				return fields[0], nil
			}
		}
	}
	return "", fmt.Errorf("cannot find loopback interface — run `netsh interface ipv4 show interfaces` and report the output")
}

func platformAddAlias(ip string) error {
	ifIndex, err := findLoopbackInterface()
	if err != nil {
		return fmt.Errorf("loopback lookup failed, refusing to modify network: %w", err)
	}
	out, err := exec.Command("netsh", "interface", "ipv4", "add", "address",
		fmt.Sprintf("interface=%s", ifIndex), "address="+ip, "mask=255.255.255.255").CombinedOutput()
	if err != nil {
		return fmt.Errorf("netsh add address %s on interface %s: %v: %s", ip, ifIndex, err, out)
	}
	return nil
}

func platformRemoveAlias(ip string) error {
	ifIndex, err := findLoopbackInterface()
	if err != nil {
		return fmt.Errorf("loopback lookup failed, refusing to modify network: %w", err)
	}
	return exec.Command("netsh", "interface", "ipv4", "delete", "address",
		fmt.Sprintf("interface=%s", ifIndex), "address="+ip).Run()
}

func platformSweepStrayAliases() ([]string, error) {
	ifIndex, err := findLoopbackInterface()
	if err != nil {
		return nil, err
	}
	out, err := exec.Command("netsh", "interface", "ipv4", "show", "ipaddresses",
		fmt.Sprintf("interface=%s", ifIndex), "level=verbose").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("cannot list addresses on loopback interface %s: %v", ifIndex, err)
	}
	var removed []string
	for _, line := range strings.Split(string(out), "\n") {
		matches := loopbackIPPattern.FindStringSubmatch(line)
		if len(matches) < 2 {
			continue
		}
		ip := matches[1]
		if exec.Command("netsh", "interface", "ipv4", "delete", "address",
			fmt.Sprintf("interface=%s", ifIndex), "address="+ip).Run() == nil {
			removed = append(removed, ip)
		}
	}
	return removed, nil
}

func platformSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
