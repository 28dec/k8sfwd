# k8sfwd

kubefwd-alike TUI port-forwarder. Connect to services by name exactly like in-cluster — each gets its own loopback IP with /etc/hosts entries.

## Requirements

- Go 1.26+
- macOS, Linux, or Windows 10+

## Install

### macOS / Linux

```bash
go install github.com/28dec/k8sfwd@latest
sudo mv "$(go env GOPATH)/bin/k8sfwd" /usr/local/bin/
```

### Windows

From an **elevated** (Run as Administrator) PowerShell:

```powershell
go install github.com/28dec/k8sfwd@latest
```

The binary lands in `%GOPATH%\bin\` which is normally already on your PATH.

## Usage

### macOS / Linux

```bash
sudo k8sfwd
```

### Windows

Run from an **elevated** PowerShell or Command Prompt:

```powershell
k8sfwd
```

## Cleanup

After a crash or `kill -9`, stale hosts entries and loopback aliases may remain.

### macOS / Linux

```bash
sudo k8sfwd cleanup
```

### Windows

From an **elevated** PowerShell or Command Prompt:

```powershell
k8sfwd cleanup
```
