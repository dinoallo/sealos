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

package kubernetes

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/runtime/kubernetes/types"
)

func TestLocalAPIServerFallsBackToMaster0(t *testing.T) {
	previous := lookupHost
	t.Cleanup(func() { lookupHost = previous })
	rt := &KubeadmRuntime{
		cluster:       testClusterWithNodes([]string{"192.0.2.10", "192.0.2.11"}, nil),
		config:        &types.Config{KubeadmConfig: types.NewKubeadmConfig(), APIServerDomain: constants.DefaultAPIServerDomain},
		kubeadmConfig: types.NewKubeadmConfig(),
	}

	// An installer outside the cluster cannot resolve the API server domain.
	lookupHost = func(string) ([]string, error) { return nil, errors.New("no such host") }
	require.Equal(t, "https://192.0.2.10:6443", rt.localAPIServer())

	// Cluster nodes keep using the API server domain.
	lookupHost = func(string) ([]string, error) { return []string{"192.0.2.10"}, nil }
	require.Equal(t, "https://apiserver.cluster.local:6443", rt.localAPIServer())
}
