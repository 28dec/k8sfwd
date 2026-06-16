package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// forwardEventKind tells the UI what happened to a forward.
type forwardEventKind int

const (
	forwardEventReady forwardEventKind = iota
	forwardEventStopped
	forwardEventFailed
	forwardEventUnsupported
	forwardEventInfo
)

// forwardEventMsg flows from forward goroutines into the bubbletea loop.
type forwardEventMsg struct {
	serviceKey string // "namespace/name"
	kind       forwardEventKind
	localIP    string
	detail     string
}

type forwardHandle struct {
	stopCh chan struct{}
}

// forwardController starts/stops one port-forward per service. Each forward
// runs in its own goroutine and reports back via the events channel.
type forwardController struct {
	connection *clusterConnection
	events     chan forwardEventMsg

	mu     sync.Mutex
	active map[string]*forwardHandle
}

func newForwardController(connection *clusterConnection, events chan forwardEventMsg) *forwardController {
	return &forwardController{connection: connection, events: events, active: map[string]*forwardHandle{}}
}

func serviceKeyOf(namespace, name string) string { return namespace + "/" + name }

func (f *forwardController) IsActive(serviceKey string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[serviceKey] != nil
}

func (f *forwardController) Start(namespace, name string) {
	serviceKey := serviceKeyOf(namespace, name)
	f.mu.Lock()
	if f.active[serviceKey] != nil {
		f.mu.Unlock()
		return
	}
	handle := &forwardHandle{stopCh: make(chan struct{})}
	f.active[serviceKey] = handle
	f.mu.Unlock()

	go f.runForward(namespace, name, serviceKey, handle)
}

func (f *forwardController) Stop(serviceKey string) {
	f.mu.Lock()
	handle := f.active[serviceKey]
	delete(f.active, serviceKey)
	f.mu.Unlock()
	if handle != nil {
		close(handle.stopCh)
	}
}

func (f *forwardController) StopAll() {
	f.mu.Lock()
	handles := f.active
	f.active = map[string]*forwardHandle{}
	f.mu.Unlock()
	for _, handle := range handles {
		close(handle.stopCh)
	}
}

// runForward is the whole lifecycle of one forward: resolve target pod,
// grab a loopback IP, write hosts entries, pump traffic until stopped or
// broken, then undo everything it did.
func (f *forwardController) runForward(namespace, name, serviceKey string, handle *forwardHandle) {
	// callers clean up what they acquired before calling fail
	fail := func(kind forwardEventKind, format string, args ...any) {
		f.mu.Lock()
		delete(f.active, serviceKey)
		f.mu.Unlock()
		f.events <- forwardEventMsg{serviceKey: serviceKey, kind: kind, detail: fmt.Sprintf(format, args...)}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	service, err := f.connection.Clientset.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		fail(forwardEventFailed, "fetching service: %v", err)
		return
	}

	targetPod, unsupportedReason, err := f.resolveTargetPod(ctx, service)
	if err != nil {
		fail(forwardEventFailed, "resolving pod: %v", err)
		return
	}
	if unsupportedReason != "" {
		fail(forwardEventUnsupported, "%s", unsupportedReason)
		return
	}

	localIP, err := globalLoopback.Acquire(serviceKey)
	if err != nil {
		fail(forwardEventFailed, "loopback alias: %v", err)
		return
	}

	var portPairs []string
	for _, svcPort := range service.Spec.Ports {
		if svcPort.Protocol != "" && svcPort.Protocol != corev1.ProtocolTCP {
			continue // port-forward is TCP only
		}
		portPairs = append(portPairs, fmt.Sprintf("%d:%d", svcPort.Port, podPortFor(svcPort, targetPod)))
	}
	if len(portPairs) == 0 {
		globalLoopback.Release(serviceKey)
		fail(forwardEventUnsupported, "service has no TCP ports")
		return
	}

	hostnames := []string{
		name,
		fmt.Sprintf("%s.%s", name, namespace),
		fmt.Sprintf("%s.%s.svc", name, namespace),
		fmt.Sprintf("%s.%s.svc.cluster.local", name, namespace),
	}
	if err := globalHosts.Set(localIP, hostnames); err != nil {
		globalLoopback.Release(serviceKey)
		fail(forwardEventFailed, "writing /etc/hosts: %v", err)
		return
	}

	restClient := f.connection.Clientset.CoreV1().RESTClient()
	portForwardURL := restClient.Post().Resource("pods").Namespace(namespace).Name(targetPod.Name).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(f.connection.RestConfig)
	if err != nil {
		_ = globalHosts.Remove(localIP)
		globalLoopback.Release(serviceKey)
		fail(forwardEventFailed, "spdy transport: %v", err)
		return
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, portForwardURL)

	readyCh := make(chan struct{})
	forwarder, err := portforward.NewOnAddresses(dialer, []string{localIP}, portPairs, handle.stopCh, readyCh, io.Discard, io.Discard)
	if err != nil {
		_ = globalHosts.Remove(localIP)
		globalLoopback.Release(serviceKey)
		fail(forwardEventFailed, "creating forwarder: %v", err)
		return
	}

	go func() {
		select {
		case <-readyCh:
			f.events <- forwardEventMsg{serviceKey: serviceKey, kind: forwardEventReady, localIP: localIP,
				detail: fmt.Sprintf("pod %s, ports %v", targetPod.Name, portPairs)}
		case <-handle.stopCh:
		}
	}()

	forwardErr := forwarder.ForwardPorts() // blocks until stop or failure

	_ = globalHosts.Remove(localIP)
	globalLoopback.Release(serviceKey)
	f.mu.Lock()
	stillTracked := f.active[serviceKey] == handle
	if stillTracked {
		delete(f.active, serviceKey)
	}
	f.mu.Unlock()

	if forwardErr != nil && stillTracked {
		// died on its own (pod gone, connection dropped) — not user-stopped
		f.events <- forwardEventMsg{serviceKey: serviceKey, kind: forwardEventFailed, detail: forwardErr.Error()}
		return
	}
	f.events <- forwardEventMsg{serviceKey: serviceKey, kind: forwardEventStopped}
}

// resolveTargetPod finds the pod to forward to: via the service selector
// when there is one, via EndpointSlices otherwise. A service whose slices
// only contain endpoints outside the cluster cannot be port-forwarded —
// that's reported as unsupported, not faked.
func (f *forwardController) resolveTargetPod(ctx context.Context, service *corev1.Service) (pod *corev1.Pod, unsupportedReason string, err error) {
	namespace := service.Namespace
	if len(service.Spec.Selector) > 0 {
		podList, err := f.connection.Clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.Set(service.Spec.Selector).String(),
		})
		if err != nil {
			return nil, "", err
		}
		for i := range podList.Items {
			if isPodReady(&podList.Items[i]) {
				return &podList.Items[i], "", nil
			}
		}
		return nil, "", fmt.Errorf("no ready pod matches selector %v", service.Spec.Selector)
	}

	// selector-less service: follow its EndpointSlices
	sliceList, err := f.connection.Clientset.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "kubernetes.io/service-name=" + service.Name,
	})
	if err != nil {
		return nil, "", err
	}
	sawExternalOnly := false
	for _, slice := range sliceList.Items {
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready != nil && !*endpoint.Conditions.Ready {
				continue
			}
			if endpoint.TargetRef == nil || endpoint.TargetRef.Kind != "Pod" {
				sawExternalOnly = true
				continue
			}
			targetPod, err := f.connection.Clientset.CoreV1().Pods(endpoint.TargetRef.Namespace).Get(ctx, endpoint.TargetRef.Name, metav1.GetOptions{})
			if err != nil {
				continue
			}
			if isPodReady(targetPod) {
				return targetPod, "", nil
			}
		}
	}
	if sawExternalOnly {
		return nil, "EndpointSlice points outside the cluster (no pod) — port-forward impossible", nil
	}
	return nil, "", fmt.Errorf("no ready endpoint in EndpointSlices")
}

func isPodReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podPortFor maps a service port to the pod's container port: numeric
// targetPort used as-is, named targetPort looked up in the pod spec,
// no targetPort falls back to the service port.
func podPortFor(svcPort corev1.ServicePort, pod *corev1.Pod) int32 {
	target := svcPort.TargetPort
	if target.Type == intstr.Int {
		if target.IntVal == 0 {
			return svcPort.Port
		}
		return target.IntVal
	}
	for _, container := range pod.Spec.Containers {
		for _, containerPort := range container.Ports {
			if containerPort.Name == target.StrVal {
				return containerPort.ContainerPort
			}
		}
	}
	return svcPort.Port
}
