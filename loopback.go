package main

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

// loopbackAllocator hands out one 127.1.x.y address per service. On macOS
// each address must be aliased onto lo0 before anything can bind it; Linux
// routes the whole 127/8 out of the box, so aliasing is a no-op there.
// Every alias we add is tracked so cleanup removes exactly ours.
type loopbackAllocator struct {
	mu          sync.Mutex
	thirdOctet  int
	fourthOctet int
	assigned    map[string]string // service key -> ip
	aliased     map[string]bool   // ips we actually aliased on lo0
}

var globalLoopback = &loopbackAllocator{
	thirdOctet:  27,
	fourthOctet: 0,
	assigned:    map[string]string{},
	aliased:     map[string]bool{},
}

func (l *loopbackAllocator) Acquire(serviceKey string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ip, ok := l.assigned[serviceKey]; ok {
		return ip, nil
	}
	l.fourthOctet++
	if l.fourthOctet > 254 {
		l.fourthOctet = 1
		l.thirdOctet++
		if l.thirdOctet > 254 {
			return "", fmt.Errorf("loopback address space exhausted (seriously, how many services are you forwarding?)")
		}
	}
	ip := fmt.Sprintf("127.1.%d.%d", l.thirdOctet, l.fourthOctet)
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("ifconfig", "lo0", "alias", ip, "up").CombinedOutput(); err != nil {
			return "", fmt.Errorf("ifconfig lo0 alias %s: %v: %s", ip, err, out)
		}
		l.aliased[ip] = true
	}
	l.assigned[serviceKey] = ip
	return ip, nil
}

func (l *loopbackAllocator) Release(serviceKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ip, ok := l.assigned[serviceKey]
	if !ok {
		return
	}
	delete(l.assigned, serviceKey)
	if l.aliased[ip] {
		_ = exec.Command("ifconfig", "lo0", "-alias", ip).Run()
		delete(l.aliased, ip)
	}
}

// sweepStrayAliases removes ALL 127.1.x.y aliases from lo0, including ones
// left behind by a crashed previous run that this process never tracked.
// macOS only; on Linux there is nothing to sweep.
func sweepStrayLoopbackAliases() (removed []string) {
	if runtime.GOOS != "darwin" {
		return nil
	}
	out, err := exec.Command("ifconfig", "lo0").CombinedOutput()
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		// looking for: inet 127.1.x.y netmask ...
		if len(fields) >= 2 && fields[0] == "inet" && strings.HasPrefix(fields[1], "127.1.") {
			if exec.Command("ifconfig", "lo0", "-alias", fields[1]).Run() == nil {
				removed = append(removed, fields[1])
			}
		}
	}
	return removed
}

// ReleaseAll removes every alias we added this session. Exit path only.
func (l *loopbackAllocator) ReleaseAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for ip := range l.aliased {
		_ = exec.Command("ifconfig", "lo0", "-alias", ip).Run()
	}
	l.aliased = map[string]bool{}
	l.assigned = map[string]string{}
}
