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
	"fmt"
	"strconv"

	"github.com/labring/sealos/pkg/utils/iputils"
)

// hostPort is one SSH target of a master or worker list.
type hostPort struct {
	host string
	port uint16
}

// hostLists parses the master and worker lists with the formats accepted by
// `sealos run` (comma lists, CIDRs and IP ranges) and rejects a host that is
// listed as both master and worker. Entries without a port use sshPort.
func hostLists(masters, nodes string, sshPort uint16) ([]hostPort, []hostPort, error) {
	masterTargets, err := listTargets(masters, sshPort)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid masters: %w", err)
	}
	nodeTargets, err := listTargets(nodes, sshPort)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid nodes: %w", err)
	}
	masterHosts := make(map[string]bool, len(masterTargets))
	for _, target := range masterTargets {
		masterHosts[target.host] = true
	}
	for _, target := range nodeTargets {
		if masterHosts[target.host] {
			return nil, nil, fmt.Errorf("node %s is also listed as a master", target.host)
		}
	}
	return masterTargets, nodeTargets, nil
}

// listTargets expands one host list into SSH targets. An entry without a
// port uses defaultPort, falling back to the standard SSH port.
func listTargets(list string, defaultPort uint16) ([]hostPort, error) {
	items, err := iputils.ParseIPList(list)
	if err != nil {
		return nil, err
	}
	if defaultPort == 0 {
		defaultPort = DefaultSSHPort
	}
	targets := make([]hostPort, 0, len(items))
	for _, item := range items {
		host, port := iputils.GetHostIPAndPortOrDefault(item, strconv.Itoa(int(defaultPort)))
		parsed, err := strconv.ParseUint(port, 10, 16)
		if err != nil || parsed == 0 {
			return nil, fmt.Errorf("invalid port in %q", item)
		}
		targets = append(targets, hostPort{host: host, port: uint16(parsed)})
	}
	return targets, nil
}
