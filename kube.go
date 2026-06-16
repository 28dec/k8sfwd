package main

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// clusterConnection bundles everything the UI needs to talk to one cluster.
type clusterConnection struct {
	KubeconfigPath string
	ContextName    string
	ClusterName    string
	RestConfig     *rest.Config
	Clientset      *kubernetes.Clientset
}

func connectToCluster(kubeconfigPath string) (*clusterConnection, error) {
	loadingRules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfigPath}
	clientConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, &clientcmd.ConfigOverrides{})

	rawConfig, err := clientConfig.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig: %w", err)
	}
	contextName := rawConfig.CurrentContext
	clusterName := ""
	if ctx, ok := rawConfig.Contexts[contextName]; ok {
		clusterName = ctx.Cluster
	}

	restConfig, err := clientConfig.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building client config: %w", err)
	}
	restConfig.Timeout = 15 * time.Second

	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("creating clientset: %w", err)
	}

	return &clusterConnection{
		KubeconfigPath: kubeconfigPath,
		ContextName:    contextName,
		ClusterName:    clusterName,
		RestConfig:     restConfig,
		Clientset:      clientset,
	}, nil
}

// countServices is a cheap connectivity probe for step 2: list services in
// all namespaces and report how many we can see.
func (c *clusterConnection) countServices(ctx context.Context) (serviceCount int, namespaceCount int, err error) {
	serviceList, err := c.Clientset.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return 0, 0, err
	}
	namespaces := map[string]bool{}
	for _, svc := range serviceList.Items {
		namespaces[svc.Namespace] = true
	}
	return len(serviceList.Items), len(namespaces), nil
}
