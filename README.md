# k8sfwd

kubefwd-alike TUI port-forwarder. Connect to services by name exactly like in-cluster — each gets its own loopback IP with /etc/hosts entries.

## Requirements

- Go 1.26+
- macOS or Linux

## Install

```bash
go install github.com/28dec/k8sfwd@latest
sudo mv $(go env GOPATH)/bin/k8sfwd /usr/local/bin/
```

## Usage

```bash
sudo k8sfwd
```

## Cleanup

After a crash or `kill -9`, stale hosts entries and loopback aliases may remain. Run:

```bash
sudo k8sfwd cleanup
```
