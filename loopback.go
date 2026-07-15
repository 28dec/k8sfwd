package main

import (
	"fmt"
	"sync"
)

type loopbackAllocator struct {
	mu          sync.Mutex
	thirdOctet  int
	fourthOctet int
	assigned    map[string]string // service key -> ip
	aliased     map[string]bool   // ips we actually aliased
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
	if err := platformAddAlias(ip); err != nil {
		return "", err
	}
	l.aliased[ip] = true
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
		_ = platformRemoveAlias(ip)
		delete(l.aliased, ip)
	}
}

func (l *loopbackAllocator) ReleaseAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for ip := range l.aliased {
		_ = platformRemoveAlias(ip)
	}
	l.aliased = map[string]bool{}
	l.assigned = map[string]string{}
}
