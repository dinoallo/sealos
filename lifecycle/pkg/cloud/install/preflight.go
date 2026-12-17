// Copyright © 2026 sealos.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package install

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/labring/sealos/pkg/distribution"
)

// Preflight check statuses.
const (
	PreflightOK   = "ok"
	PreflightWarn = "warn"
	PreflightFail = "fail"
	PreflightSkip = "skip"
)

// PreflightCheck is one installation preflight result.
type PreflightCheck struct {
	Name    string
	Status  string
	Message string
}

const preflightMinimumDiskKB = 10 * 1024 * 1024 // 10 GiB

// Preflight runs best-effort installation checks. The first master is probed
// for SSH, disk, ports and services; every other master and worker is probed
// for SSH and disk so an unreachable node surfaces before the master is
// initialized. Checks that require a remote node are skipped when no master is
// configured or when the SSH key is not available. A failed check does not
// prevent the caller from continuing; the CLI decides how to report the
// results.
func (i *Installer) Preflight(ctx context.Context, manifest *distribution.Manifest, resolved []distribution.ResolvedPackage) ([]PreflightCheck, error) {
	checks := make([]PreflightCheck, 0, 7)
	if err := i.Config.ValidateForManifest(manifest); err != nil {
		checks = append(checks, PreflightCheck{Name: "configuration", Status: PreflightFail, Message: err.Error()})
	} else {
		checks = append(checks, PreflightCheck{Name: "configuration", Status: PreflightOK, Message: "valid"})
	}
	if manifest == nil {
		checks = append(checks, PreflightCheck{Name: "manifest", Status: PreflightFail, Message: "distribution manifest is nil"})
		return checks, nil
	}
	checks = append(checks, PreflightCheck{Name: "manifest", Status: PreflightOK, Message: fmt.Sprintf("%s with %d packages", manifest.Ref(), len(resolved))})

	masters, workers, err := hostLists(i.Config.Masters, i.Config.Nodes, i.Config.SSHPort)
	if err != nil {
		checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightFail, Message: err.Error()})
		return checks, nil
	}
	if len(masters) == 0 {
		checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightSkip, Message: "no master nodes configured"})
		return checks, nil
	}
	if i.Runner == nil {
		checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightFail, Message: "installer command runner is nil"})
		return checks, nil
	}
	if strings.TrimSpace(i.Config.SSHKey) == "" {
		checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightSkip, Message: "no SSH private key configured; password authentication is not checked"})
		return checks, nil
	}

	primary := masters[0]
	if err := i.Runner.Run(ctx, i.sshCommand(primary, "true")); err != nil {
		checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightFail, Message: err.Error()})
		return checks, nil
	}
	checks = append(checks, PreflightCheck{Name: "ssh", Status: PreflightOK, Message: fmt.Sprintf("%s@%s reachable", i.Config.User, primary.host)})

	checks = append(checks, i.preflightDisk(ctx, primary, "disk"))
	checks = append(checks, i.preflightPorts(ctx, primary))
	checks = append(checks, i.preflightService(ctx, primary, "containerd", "systemctl is-active containerd 2>/dev/null"))
	checks = append(checks, i.preflightService(ctx, primary, "registry", "curl -fsS http://127.0.0.1:5000/v2/ >/dev/null 2>&1 && echo ok"))

	others := make([]hostPort, 0, len(masters)-1+len(workers))
	others = append(others, masters[1:]...)
	others = append(others, workers...)
	checks = append(checks, i.preflightOtherHosts(ctx, primary, others)...)
	return checks, nil
}

// preflightOtherHosts checks SSH reachability and disk space on every target
// other than the first master. Registry and Cloud ports only matter on the
// first master, which is the installation entry point.
func (i *Installer) preflightOtherHosts(ctx context.Context, primary hostPort, others []hostPort) []PreflightCheck {
	checks := make([]PreflightCheck, 0, 2*len(others))
	checked := map[string]bool{primary.host: true}
	for _, target := range others {
		if checked[target.host] {
			continue
		}
		checked[target.host] = true
		name := "ssh(" + target.host + ")"
		if err := i.Runner.Run(ctx, i.sshCommand(target, "true")); err != nil {
			checks = append(checks, PreflightCheck{Name: name, Status: PreflightFail, Message: err.Error()})
			continue
		}
		checks = append(checks, PreflightCheck{Name: name, Status: PreflightOK, Message: fmt.Sprintf("%s@%s reachable", i.Config.User, target.host)})
		checks = append(checks, i.preflightDisk(ctx, target, "disk("+target.host+")"))
	}
	return checks
}

func (i *Installer) preflightDisk(ctx context.Context, target hostPort, name string) PreflightCheck {
	output, err := i.Runner.Output(ctx, i.sshCommand(target, "df -Pk /var/lib/containerd 2>/dev/null || df -Pk /"))
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: fmt.Sprintf("could not inspect disk space: %v", err)}
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) < 2 {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: "could not parse df output"}
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: "could not parse df output"}
	}
	availableKB, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: fmt.Sprintf("could not parse available disk space: %v", err)}
	}
	if availableKB < preflightMinimumDiskKB {
		return PreflightCheck{Name: name, Status: PreflightFail, Message: fmt.Sprintf("%.1f GiB available, %d GiB required", float64(availableKB)/1024/1024, preflightMinimumDiskKB/1024/1024)}
	}
	return PreflightCheck{Name: name, Status: PreflightOK, Message: fmt.Sprintf("%.1f GiB available", float64(availableKB)/1024/1024)}
}

func (i *Installer) preflightPorts(ctx context.Context, target hostPort) PreflightCheck {
	const name = "ports"
	output, err := i.Runner.Output(ctx, i.sshCommand(target, "ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null"))
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: fmt.Sprintf("could not inspect listening ports: %v", err)}
	}
	ports := []uint16{i.Config.CloudPort, 5000}
	for _, port := range ports {
		if strings.Contains(string(output), fmt.Sprintf(":%d ", port)) || strings.Contains(string(output), fmt.Sprintf(":%d\n", port)) {
			return PreflightCheck{Name: name, Status: PreflightWarn, Message: fmt.Sprintf("port %d is already in use", port)}
		}
	}
	return PreflightCheck{Name: name, Status: PreflightOK, Message: fmt.Sprintf("ports %d and 5000 are free", i.Config.CloudPort)}
}

func (i *Installer) preflightService(ctx context.Context, target hostPort, name, command string) PreflightCheck {
	output, err := i.Runner.Output(ctx, i.sshCommand(target, command))
	value := strings.TrimSpace(string(output))
	if err != nil || (value != "active" && value != "ok") {
		return PreflightCheck{Name: name, Status: PreflightWarn, Message: fmt.Sprintf("%s is not ready yet; the installer will configure it", name)}
	}
	return PreflightCheck{Name: name, Status: PreflightOK, Message: fmt.Sprintf("%s is ready", name)}
}

// sshCommand builds a non-interactive ssh probe. New hosts are accepted like
// the sealos SSH client does, while a changed host key is still rejected.
func (i *Installer) sshCommand(target hostPort, remoteCommand string) Command {
	args := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=5", "-p", strconv.Itoa(int(target.port))}
	if key := strings.TrimSpace(i.Config.SSHKey); key != "" {
		args = append(args, "-i", key)
	}
	user := strings.TrimSpace(i.Config.User)
	if user == "" {
		user = "root"
	}
	args = append(args, fmt.Sprintf("%s@%s", user, target.host), "--", remoteCommand)
	return Command{Name: "ssh", Args: args}
}
