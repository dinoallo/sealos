// Copyright 2026 sealos.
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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	osExec "os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/labring/sealos/pkg/clusterfile"
	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/distribution"
	v2 "github.com/labring/sealos/pkg/types/v1beta1"
	"sigs.k8s.io/yaml"
)

const (
	DefaultDistribution         = "cloud-pro@v5.1.2-rc6"
	DefaultRegistry             = "sealos.hub:5000"
	DefaultRegistryPass         = "passw0rd"
	DefaultCloudPort            = 443
	DefaultSSHPort              = 22
	DefaultServiceNodePortRange = "30000-50000"
	// An empty version lets each distribution select its first Cilium package.
	DefaultCiliumVersion = ""
	DefaultWaitTimeout   = 30 * time.Minute
	cloudRuntimeRoot     = "/root/.sealos/cloud"
)

const cloudRuntimeTools = `#!/usr/bin/env bash

GLOBAL_VALUES_FILE="${SEALOS_GLOBAL_VALUES_FILE:-/root/.sealos/cloud/values/global.yaml}"

read_yaml_file_path() {
  local path="${1:-}"
  if command -v yq >/dev/null 2>&1 && [ -f "${GLOBAL_VALUES_FILE}" ]; then
    yq e -r "${path} // \"\"" "${GLOBAL_VALUES_FILE}" 2>/dev/null || true
    return 0
  fi

  case "${path}" in
    .global.cluster.podCIDR) awk -F: '/podCIDR:/ {gsub(/[ "\\047]/, "", $2); print $2; exit}' "${GLOBAL_VALUES_FILE}" ;;
    .global.cluster.serviceNodePortRange) awk -F: '/serviceNodePortRange:/ {gsub(/[ "\\047]/, "", $2); print $2; exit}' "${GLOBAL_VALUES_FILE}" ;;
    .global.network.cilium.maskSize) awk -F: '/maskSize:/ {gsub(/[ "\\047]/, "", $2); print $2; exit}' "${GLOBAL_VALUES_FILE}" ;;
    .global.network.cilium.native) awk -F: '/native:/ {gsub(/[ "\\047]/, "", $2); print $2; exit}' "${GLOBAL_VALUES_FILE}" ;;
    .global.os.isKylinV10) awk -F: '/isKylinV10:/ {gsub(/[ "\\047]/, "", $2); print $2; exit}' "${GLOBAL_VALUES_FILE}" ;;
    *) printf '' ;;
  esac
}

ensure_global_values_ready_for_component() {
  if [ ! -s "${GLOBAL_VALUES_FILE}" ]; then
    echo "global values file is missing: ${GLOBAL_VALUES_FILE}" >&2
    return 1
  fi
}

get_global_value() {
  read_yaml_file_path "$@"
}

helm_default_values() {
  return 0
}

bool_is_true() {
  case "${1:-}" in
    true|TRUE|yes|YES|y|Y|1|on) return 0 ;;
    *) return 1 ;;
  esac
}

global_http_disable_https() {
  bool_is_true "$(read_yaml_file_path '.global.http.disableHttps')"
}

global_http_scheme() {
  if global_http_disable_https; then
    printf 'http'
  else
    printf 'https'
  fi
}

global_http_effective_port() {
  if global_http_disable_https; then
    read_yaml_file_path '.global.http.httpPort'
  else
    read_yaml_file_path '.global.http.httpsPort'
  fi
}

global_http_port_suffix() {
  local scheme="${1:-$(global_http_scheme)}"
  local port="${2:-$(global_http_effective_port)}"
  if [ "${scheme}" = "http" ] && [ "${port}" = "80" ]; then
    return 0
  fi
  if [ "${scheme}" = "https" ] && [ "${port}" = "443" ]; then
    return 0
  fi
  printf ':%s' "${port}"
}

global_http_external_url() {
  local host="${1:-}"
  local path="${2:-}"
  local scheme="$(global_http_scheme)"
  local port="$(global_http_effective_port)"
  printf '%s://%s%s%s' "${scheme}" "${host}" "$(global_http_port_suffix "${scheme}" "${port}")" "${path}"
}
`

// Config contains the inputs required by the Sealos Cloud installer.
type Config struct {
	Distribution         string
	DistributionManifest *distribution.Manifest
	PackageMode          distribution.ResolveMode
	SourceRoot           string
	BuildCache           string
	StateDir             string
	ClusterName          string
	TargetID             string
	RepositoryCommit     string
	Masters              string
	Nodes                string

	User         string
	SSHPassword  string
	SSHKey       string
	SSHKeyPasswd string
	SSHPort      uint16
	RegistryPass string

	CloudDomain            string
	CloudPort              uint16
	MaxPods                int
	OpenEBSStorage         string
	OpenEBSLVMVolumeGroup  string
	OpenEBSLVMVolumeGroups string
	EnableOpenebsNFSCSI    bool
	ContainerdStorage      string
	PodCIDR                string
	ServiceCIDR            string
	ServiceNodePortRange   string
	CiliumVersion          string
	CiliumMaskSize         string

	CertPath    string
	KeyPath     string
	EnableACME  bool
	Proxy       bool
	DryRun      bool
	RetryFailed bool
	ConfigDir   string
	WaitTimeout time.Duration
}

// configDuration accepts the human-readable duration format used by the CLI
// while retaining JSON/YAML decoding errors for malformed values.
type configDuration time.Duration

func (d *configDuration) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err == nil {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", value, err)
		}
		*d = configDuration(parsed)
		return nil
	}

	var nanos int64
	if err := json.Unmarshal(data, &nanos); err != nil {
		return errors.New("duration must be a string such as 30m or an integer number of nanoseconds")
	}
	*d = configDuration(nanos)
	return nil
}

// ConfigFile is the optional YAML configuration file consumed by the native
// distribution installer. Pointer fields distinguish omitted values from
// explicit false, zero, and empty values.
type ConfigFile struct {
	Distribution             *string          `json:"distribution,omitempty" yaml:"distribution,omitempty"`
	DistributionManifestData *json.RawMessage `json:"distributionManifest,omitempty" yaml:"distributionManifest,omitempty"`
	PackageMode              *string          `json:"packageMode,omitempty" yaml:"packageMode,omitempty"`
	SourceRoot               *string          `json:"sourceRoot,omitempty" yaml:"sourceRoot,omitempty"`
	BuildCache               *string          `json:"buildCache,omitempty" yaml:"buildCache,omitempty"`
	StateDir                 *string          `json:"stateDir,omitempty" yaml:"stateDir,omitempty"`
	ClusterName              *string          `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	TargetID                 *string          `json:"targetID,omitempty" yaml:"targetID,omitempty"`
	Masters                  *string          `json:"masters,omitempty" yaml:"masters,omitempty"`
	Nodes                    *string          `json:"nodes,omitempty" yaml:"nodes,omitempty"`
	User                     *string          `json:"user,omitempty" yaml:"user,omitempty"`
	SSHPassword              *string          `json:"sshPassword,omitempty" yaml:"sshPassword,omitempty"`
	SSHKey                   *string          `json:"sshKey,omitempty" yaml:"sshKey,omitempty"`
	SSHKeyPasswd             *string          `json:"sshKeyPassphrase,omitempty" yaml:"sshKeyPassphrase,omitempty"`
	SSHPort                  *uint16          `json:"sshPort,omitempty" yaml:"sshPort,omitempty"`
	RegistryPass             *string          `json:"registryPassword,omitempty" yaml:"registryPassword,omitempty"`
	CloudDomain              *string          `json:"cloudDomain,omitempty" yaml:"cloudDomain,omitempty"`
	CloudPort                *uint16          `json:"cloudPort,omitempty" yaml:"cloudPort,omitempty"`
	MaxPods                  *int             `json:"maxPods,omitempty" yaml:"maxPods,omitempty"`
	OpenEBSStorage           *string          `json:"openebsStorage,omitempty" yaml:"openebsStorage,omitempty"`
	OpenEBSLVMVolumeGroup    *string          `json:"openebsLvmVolumeGroup,omitempty" yaml:"openebsLvmVolumeGroup,omitempty"`
	OpenEBSLVMVolumeGroups   *string          `json:"openebsLvmVolumeGroups,omitempty" yaml:"openebsLvmVolumeGroups,omitempty"`
	EnableOpenebsNFSCSI      *bool            `json:"enableOpenebsNFSCSI,omitempty" yaml:"enableOpenebsNFSCSI,omitempty"`
	ContainerdStorage        *string          `json:"containerdStorage,omitempty" yaml:"containerdStorage,omitempty"`
	PodCIDR                  *string          `json:"podCIDR,omitempty" yaml:"podCIDR,omitempty"`
	ServiceCIDR              *string          `json:"serviceCIDR,omitempty" yaml:"serviceCIDR,omitempty"`
	ServiceNodePortRange     *string          `json:"serviceNodePortRange,omitempty" yaml:"serviceNodePortRange,omitempty"`
	CiliumVersion            *string          `json:"ciliumVersion,omitempty" yaml:"ciliumVersion,omitempty"`
	CiliumMaskSize           *string          `json:"ciliumMaskSize,omitempty" yaml:"ciliumMaskSize,omitempty"`
	CertPath                 *string          `json:"certPath,omitempty" yaml:"certPath,omitempty"`
	KeyPath                  *string          `json:"keyPath,omitempty" yaml:"keyPath,omitempty"`
	EnableACME               *bool            `json:"enableACME,omitempty" yaml:"enableACME,omitempty"`
	Proxy                    *bool            `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	DryRun                   *bool            `json:"dryRun,omitempty" yaml:"dryRun,omitempty"`
	RetryFailed              *bool            `json:"retryFailed,omitempty" yaml:"retryFailed,omitempty"`
	ConfigDir                *string          `json:"configDir,omitempty" yaml:"configDir,omitempty"`
	WaitTimeout              *configDuration  `json:"waitTimeout,omitempty" yaml:"waitTimeout,omitempty"`
}

// LoadConfigFile reads a strict YAML configuration file. An empty path means
// that no file was requested and returns an empty configuration.
func LoadConfigFile(path string) (ConfigFile, error) {
	if strings.TrimSpace(path) == "" {
		return ConfigFile{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigFile{}, fmt.Errorf("read installation config %q: %w", path, err)
	}
	var config ConfigFile
	if err := yaml.UnmarshalStrict(data, &config); err != nil {
		return ConfigFile{}, fmt.Errorf("decode installation config %q: %w", path, err)
	}
	return config, nil
}

// Apply overlays the file values on cfg unless the corresponding key is
// already marked as overridden. The returned map also marks values supplied by
// the file, so interactive prompts can avoid asking for them again.
func (f ConfigFile) Apply(cfg *Config, overridden map[string]bool) map[string]bool {
	provided := make(map[string]bool, len(overridden))
	for key, value := range overridden {
		provided[key] = value
	}
	setString := func(key string, value *string, target *string) {
		if value != nil && !provided[key] {
			*target = *value
			provided[key] = true
		}
	}
	setUint16 := func(key string, value *uint16, target *uint16) {
		if value != nil && !provided[key] {
			*target = *value
			provided[key] = true
		}
	}
	setInt := func(key string, value *int, target *int) {
		if value != nil && !provided[key] {
			*target = *value
			provided[key] = true
		}
	}
	setBool := func(key string, value *bool, target *bool) {
		if value != nil && !provided[key] {
			*target = *value
			provided[key] = true
		}
	}

	setString("distribution", f.Distribution, &cfg.Distribution)
	setString("packageMode", f.PackageMode, (*string)(&cfg.PackageMode))
	setString("sourceRoot", f.SourceRoot, &cfg.SourceRoot)
	setString("buildCache", f.BuildCache, &cfg.BuildCache)
	if f.DistributionManifestData != nil && !provided["distributionManifest"] {
		manifest, err := distribution.LoadDistributionFromYAML(*f.DistributionManifestData)
		if err == nil {
			cfg.DistributionManifest = manifest
			provided["distributionManifest"] = true
		} else {
			fmt.Fprintf(os.Stderr, "warning: failed to parse inline distribution manifest: %v\n", err)
		}
	}
	setString("stateDir", f.StateDir, &cfg.StateDir)
	setString("cluster", f.ClusterName, &cfg.ClusterName)
	setString("targetID", f.TargetID, &cfg.TargetID)
	setString("masters", f.Masters, &cfg.Masters)
	setString("nodes", f.Nodes, &cfg.Nodes)
	setString("user", f.User, &cfg.User)
	setString("sshPassword", f.SSHPassword, &cfg.SSHPassword)
	setString("sshKey", f.SSHKey, &cfg.SSHKey)
	setString("sshKeyPassphrase", f.SSHKeyPasswd, &cfg.SSHKeyPasswd)
	setUint16("sshPort", f.SSHPort, &cfg.SSHPort)
	setString("registryPassword", f.RegistryPass, &cfg.RegistryPass)
	setString("cloudDomain", f.CloudDomain, &cfg.CloudDomain)
	setUint16("cloudPort", f.CloudPort, &cfg.CloudPort)
	setInt("maxPods", f.MaxPods, &cfg.MaxPods)
	setString("openebsStorage", f.OpenEBSStorage, &cfg.OpenEBSStorage)
	setString("openebsLvmVolumeGroup", f.OpenEBSLVMVolumeGroup, &cfg.OpenEBSLVMVolumeGroup)
	setString("openebsLvmVolumeGroups", f.OpenEBSLVMVolumeGroups, &cfg.OpenEBSLVMVolumeGroups)
	setBool("enableOpenebsNFSCSI", f.EnableOpenebsNFSCSI, &cfg.EnableOpenebsNFSCSI)
	setString("containerdStorage", f.ContainerdStorage, &cfg.ContainerdStorage)
	setString("podCIDR", f.PodCIDR, &cfg.PodCIDR)
	setString("serviceCIDR", f.ServiceCIDR, &cfg.ServiceCIDR)
	setString("serviceNodePortRange", f.ServiceNodePortRange, &cfg.ServiceNodePortRange)
	setString("ciliumVersion", f.CiliumVersion, &cfg.CiliumVersion)
	setString("ciliumMaskSize", f.CiliumMaskSize, &cfg.CiliumMaskSize)
	setString("certPath", f.CertPath, &cfg.CertPath)
	setString("keyPath", f.KeyPath, &cfg.KeyPath)
	setBool("enableACME", f.EnableACME, &cfg.EnableACME)
	setBool("proxy", f.Proxy, &cfg.Proxy)
	setBool("dryRun", f.DryRun, &cfg.DryRun)
	setBool("retryFailed", f.RetryFailed, &cfg.RetryFailed)
	setString("configDir", f.ConfigDir, &cfg.ConfigDir)
	if f.WaitTimeout != nil && !provided["waitTimeout"] {
		cfg.WaitTimeout = time.Duration(*f.WaitTimeout)
		provided["waitTimeout"] = true
	}
	return provided
}

func (c Config) ValidateReset() error {
	if strings.TrimSpace(c.Masters) == "" {
		return errors.New("masters are required")
	}
	if _, _, err := hostLists(c.Masters, c.Nodes, c.SSHPort); err != nil {
		return err
	}
	if strings.TrimSpace(c.User) == "" {
		return errors.New("SSH user is required")
	}
	if c.SSHPort == 0 {
		return errors.New("SSH port must be greater than zero")
	}
	return nil
}

// DefaultConfig returns the defaults used by the native installer.
func DefaultConfig() Config {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/root"
	}
	return Config{
		Distribution: DefaultDistribution,
		User:         "root",
		SSHKey:       filepath.Join(home, ".ssh", "id_rsa"),
		SSHPort:      DefaultSSHPort,
		RegistryPass: DefaultRegistryPass,
		PackageMode:  distribution.ResolveRemote,
		// Absolute local source paths are owned by individual packages. This
		// remains a fallback for legacy manifests that use relative paths.
		SourceRoot:           currentDirectory(),
		BuildCache:           distribution.DefaultBuildCacheDir(),
		StateDir:             distribution.DefaultPackageStateDir,
		ClusterName:          "default",
		CloudPort:            DefaultCloudPort,
		MaxPods:              120,
		ContainerdStorage:    "/var/lib/containerd",
		PodCIDR:              "100.64.0.0/10",
		ServiceCIDR:          "10.96.0.0/22",
		ServiceNodePortRange: DefaultServiceNodePortRange,
		CiliumVersion:        DefaultCiliumVersion,
		CiliumMaskSize:       "24",
		ConfigDir:            filepath.Join(home, ".sealos", "cloud"),
		WaitTimeout:          DefaultWaitTimeout,
	}
}

func currentDirectory() string {
	directory, err := os.Getwd()
	if err != nil {
		return "."
	}
	return directory
}

// ConfigFromEnv keeps install-v2.sh users compatible while the CLI becomes the
// primary interface. Explicit CLI flags are applied after this function.
func ConfigFromEnv(lookup func(string) (string, bool)) Config {
	cfg := DefaultConfig()
	setString := func(key string, target *string) {
		if lookup == nil {
			return
		}
		if value, ok := lookup(key); ok {
			*target = value
		}
	}
	setBool := func(key string, target *bool) {
		if lookup == nil {
			return
		}
		if value, ok := lookup(key); ok {
			*target = strings.EqualFold(value, "true") || value == "1" || strings.EqualFold(value, "yes")
		}
	}
	setInt := func(key string, target *int) {
		if lookup == nil {
			return
		}
		if value, ok := lookup(key); ok {
			if parsed, err := strconv.Atoi(value); err == nil {
				*target = parsed
			}
		}
	}
	setUint16 := func(key string, target *uint16) {
		if lookup == nil {
			return
		}
		if value, ok := lookup(key); ok {
			if parsed, err := strconv.ParseUint(value, 10, 16); err == nil {
				*target = uint16(parsed)
			}
		}
	}

	setString("SEALOS_V2_DISTRIBUTION", &cfg.Distribution)
	setString("SEALOS_V2_PACKAGE_MODE", (*string)(&cfg.PackageMode))
	setString("SEALOS_V2_SOURCE_ROOT", &cfg.SourceRoot)
	setString("SEALOS_V2_BUILD_CACHE", &cfg.BuildCache)
	setString("SEALOS_PACKAGE_STATE_DIR", &cfg.StateDir)
	setString("SEALOS_PACKAGE_CLUSTER", &cfg.ClusterName)
	setString("SEALOS_PACKAGE_TARGET_ID", &cfg.TargetID)
	setString("SEALOS_V2_MASTERS", &cfg.Masters)
	setString("SEALOS_V2_NODES", &cfg.Nodes)
	setString("SEALOS_V2_SSH_KEY", &cfg.SSHKey)
	setString("SEALOS_V2_SSH_PASSWORD", &cfg.SSHPassword)
	setString("SEALOS_V2_REGISTRY_PASSWORD", &cfg.RegistryPass)
	setString("SEALOS_V2_CLOUD_DOMAIN", &cfg.CloudDomain)
	setString("SEALOS_V2_OPENEBS_STORAGE", &cfg.OpenEBSStorage)
	setString("SEALOS_V2_OPENEBS_LVM_VG", &cfg.OpenEBSLVMVolumeGroup)
	setString("SEALOS_V2_OPENEBS_LVM_VGS", &cfg.OpenEBSLVMVolumeGroups)
	setBool("SEALOS_V2_OPENEBS_NFS_CSI", &cfg.EnableOpenebsNFSCSI)
	setString("SEALOS_V2_CONTAINERD_STORAGE", &cfg.ContainerdStorage)
	setString("SEALOS_V2_POD_CIDR", &cfg.PodCIDR)
	setString("SEALOS_V2_SERVICE_CIDR", &cfg.ServiceCIDR)
	setString("SEALOS_V2_SERVICE_NODEPORT_RANGE", &cfg.ServiceNodePortRange)
	setString("SEALOS_V2_CILIUM_VERSION", &cfg.CiliumVersion)
	setString("SEALOS_V2_CILIUM_MASKSIZE", &cfg.CiliumMaskSize)
	setString("SEALOS_V2_CERT_PATH", &cfg.CertPath)
	setString("SEALOS_V2_KEY_PATH", &cfg.KeyPath)
	setUint16("SEALOS_V2_CLOUD_PORT", &cfg.CloudPort)
	setUint16("SEALOS_V2_SSH_PORT", &cfg.SSHPort)
	setInt("SEALOS_V2_MAX_POD", &cfg.MaxPods)
	setBool("SEALOS_V2_PROXY", &cfg.Proxy)
	setBool("SEALOS_V2_DRY_RUN", &cfg.DryRun)
	setBool("SEALOS_V2_RETRY_FAILED", &cfg.RetryFailed)
	setBool("SEALOS_V2_ENABLE_ACME", &cfg.EnableACME)
	return cfg
}

func (c Config) Validate() error {
	return c.validate(true)
}

// ValidateForManifest validates the configuration in the context of the
// distribution being installed. Only the Cloud distribution requires a cloud
// domain; platform distributions do not install a Cloud ingress.
func (c Config) ValidateForManifest(manifest *distribution.Manifest) error {
	return c.validate(manifest != nil && manifest.Name == "cloud")
}

func (c Config) validate(requireCloudDomain bool) error {
	if strings.TrimSpace(c.Distribution) == "" {
		return errors.New("distribution is required")
	}
	if !c.PackageMode.Valid() {
		return fmt.Errorf("unsupported package mode %q", c.PackageMode)
	}
	if strings.TrimSpace(c.Masters) == "" {
		return errors.New("masters are required")
	}
	if _, _, err := hostLists(c.Masters, c.Nodes, c.SSHPort); err != nil {
		return err
	}
	if requireCloudDomain && strings.TrimSpace(c.CloudDomain) == "" {
		return errors.New("cloud domain is required")
	}
	if err := validateServiceNodePortRange(c.ServiceNodePortRange); err != nil {
		return err
	}
	if err := validateOpenEBSLVM(c.OpenEBSLVMVolumeGroup, c.OpenEBSLVMVolumeGroups); err != nil {
		return err
	}
	if prefix := strings.TrimSpace(c.OpenEBSStorage); prefix != "" && !openEBSStoragePrefixPattern.MatchString(prefix) {
		return fmt.Errorf("OpenEBS storage path %q must be an absolute path made of letters, digits, '.', '_', '-' and '/'", prefix)
	}
	if c.SSHPort == 0 {
		return errors.New("ssh port must be greater than zero")
	}
	if c.CloudPort == 0 {
		return errors.New("cloud port must be greater than zero")
	}
	if c.MaxPods <= 0 {
		return errors.New("max pods must be greater than zero")
	}
	if c.RegistryPass == "" {
		return errors.New("registry password is required")
	}
	if c.WaitTimeout <= 0 {
		return errors.New("wait timeout must be greater than zero")
	}
	if strings.TrimSpace(c.ConfigDir) == "" {
		return errors.New("config directory is required")
	}
	if strings.TrimSpace(c.StateDir) == "" {
		return errors.New("package state directory is required")
	}
	if strings.TrimSpace(c.ClusterName) == "" || filepath.Base(c.ClusterName) != c.ClusterName || c.ClusterName == "." || c.ClusterName == ".." {
		return fmt.Errorf("cluster name or ID %q is invalid", c.ClusterName)
	}
	if (c.CertPath == "") != (c.KeyPath == "") {
		return errors.New("cert path and key path must be provided together")
	}
	if c.EnableACME && c.CertPath != "" {
		return errors.New("acme and custom certificates cannot be enabled together")
	}
	if c.CertPath != "" {
		for name, value := range map[string]string{"certificate": c.CertPath, "key": c.KeyPath} {
			if !filepath.IsAbs(value) {
				return fmt.Errorf("%s path must be absolute: %s", name, value)
			}
			info, err := os.Stat(value)
			if err != nil {
				return fmt.Errorf("%s file %s: %w", name, value, err)
			}
			if info.IsDir() {
				return fmt.Errorf("%s path is a directory: %s", name, value)
			}
		}
	}
	return nil
}

type Images struct {
	Kubernetes                     string
	Cilium                         string
	CertManager                    string
	Helm                           string
	OpenEBS                        string
	Higress                        string
	KubeBlocks                     string
	Cockroach                      string
	MetricsServer                  string
	VictoriaMetricsKubernetesStack string
	Cloud                          string
	Finish                         string
	Certs                          string
	CloudDesktopFrontend           string
	CloudUserController            string
	CloudTerminalController        string
	CloudAppController             string
	CloudResourcesController       string
	CloudAccountController         string
	CloudAccountService            string
	CloudLicenseController         string
	CloudJobInitController         string
	CloudJobHeartbeatController    string
	CloudApplaunchpadFrontend      string
	CloudTerminalFrontend          string
	CloudDBProviderFrontend        string
	CloudCostCenterFrontend        string
	CloudTemplateFrontend          string
	CloudLicenseFrontend           string
	CloudDatabaseService           string
	CloudLaunchpadService          string
	CloudAdmissionWebhook          string
	CloudNodeController            string
	CloudVlogsService              string
}

func ResolveImages(manifest *distribution.Manifest) (Images, error) {
	images, _, err := ResolveImagesWithOptions(manifest, distribution.ResolveOptions{Mode: distribution.ResolveRemote})
	return images, err
}

// ValidateManifest checks whether the installer can consume a package-based
// distribution.
func ValidateManifest(manifest *distribution.Manifest, options distribution.ResolveOptions) error {
	if manifest == nil {
		return errors.New("distribution manifest is nil")
	}
	if manifest.Name == "cloud" {
		_, _, err := ResolveImagesWithOptions(manifest, options)
		return err
	}
	_, err := distribution.ResolvePackages(manifest, options)
	return err
}

func ResolveImagesWithOptions(manifest *distribution.Manifest, options distribution.ResolveOptions) (Images, []distribution.BuildPlan, error) {
	images, _, plans, err := resolveImagesWithPackages(manifest, options)
	return images, plans, err
}

// resolveImagesWithPackages also returns the resolved packages so callers can
// map the executed images back to the packages that own them.
func resolveImagesWithPackages(manifest *distribution.Manifest, options distribution.ResolveOptions) (Images, []distribution.ResolvedPackage, []distribution.BuildPlan, error) {
	if manifest == nil {
		return Images{}, nil, nil, errors.New("distribution manifest is nil")
	}
	if manifest.Name != "cloud" {
		return Images{}, nil, nil, fmt.Errorf("distribution %s is not supported by the cloud installer", manifest.Ref())
	}
	resolved, err := distribution.ResolvePackages(manifest, options)
	if err != nil {
		return Images{}, nil, nil, err
	}

	var images Images
	assign := []struct {
		name   string
		target *string
	}{
		{"kubernetes", &images.Kubernetes}, {"cilium", &images.Cilium}, {"cert-manager", &images.CertManager},
		{"helm", &images.Helm}, {"openebs", &images.OpenEBS}, {"higress", &images.Higress},
		{"kubeblocks", &images.KubeBlocks}, {"cockroach", &images.Cockroach}, {"metrics-server", &images.MetricsServer},
		{"victoria-metrics-k8s-stack", &images.VictoriaMetricsKubernetesStack}, {"sealos-cloud", &images.Cloud},
		{"sealos-finish", &images.Finish}, {"sealos-certs", &images.Certs},
		{"sealos-cloud-desktop-frontend", &images.CloudDesktopFrontend}, {"sealos-cloud-user-controller", &images.CloudUserController},
		{"sealos-cloud-terminal-controller", &images.CloudTerminalController}, {"sealos-cloud-app-controller", &images.CloudAppController},
		{"sealos-cloud-resources-controller", &images.CloudResourcesController}, {"sealos-cloud-account-controller", &images.CloudAccountController},
		{"sealos-cloud-account-service", &images.CloudAccountService}, {"sealos-cloud-license-controller", &images.CloudLicenseController},
		{"sealos-cloud-job-init-controller", &images.CloudJobInitController}, {"sealos-cloud-job-heartbeat-controller", &images.CloudJobHeartbeatController},
		{"sealos-cloud-applaunchpad-frontend", &images.CloudApplaunchpadFrontend}, {"sealos-cloud-terminal-frontend", &images.CloudTerminalFrontend},
		{"sealos-cloud-dbprovider-frontend", &images.CloudDBProviderFrontend}, {"sealos-cloud-costcenter-frontend", &images.CloudCostCenterFrontend},
		{"sealos-cloud-template-frontend", &images.CloudTemplateFrontend}, {"sealos-cloud-license-frontend", &images.CloudLicenseFrontend},
		{"sealos-cloud-database-service", &images.CloudDatabaseService}, {"sealos-cloud-launchpad-service", &images.CloudLaunchpadService},
	}
	byName := make(map[string]distribution.ResolvedPackage, len(resolved))
	for _, item := range resolved {
		name := item.Package.Name
		if _, exists := byName[name]; exists {
			return Images{}, nil, nil, fmt.Errorf("distribution %s contains duplicate package name %q", manifest.Ref(), name)
		}
		byName[name] = item
	}
	get := func(name string) (string, error) {
		item, ok := byName[name]
		if !ok {
			return "", fmt.Errorf("distribution %s is missing package %q", manifest.Ref(), name)
		}
		return item.Image, nil
	}
	for _, item := range assign {
		image, err := get(item.name)
		if err != nil {
			return Images{}, nil, nil, err
		}
		*item.target = image
	}
	plans := make([]distribution.BuildPlan, 0)
	for _, item := range resolved {
		if item.Build != nil {
			plans = append(plans, *item.Build)
		}
	}
	return images, resolved, plans, nil
}

// rewriteProxyImage routes ghcr.io images through the docker proxy.
func rewriteProxyImage(image string) string {
	if strings.HasPrefix(image, "ghcr.io/") {
		return "ghcr.dockerproxy.net/" + strings.TrimPrefix(image, "ghcr.io/")
	}
	return image
}

func (i Images) RewriteProxy() Images {
	rewrite := rewriteProxyImage
	return Images{
		Kubernetes: rewrite(i.Kubernetes), Cilium: rewrite(i.Cilium), CertManager: rewrite(i.CertManager),
		Helm: rewrite(i.Helm), OpenEBS: rewrite(i.OpenEBS), Higress: rewrite(i.Higress),
		KubeBlocks: rewrite(i.KubeBlocks), Cockroach: rewrite(i.Cockroach), MetricsServer: rewrite(i.MetricsServer),
		VictoriaMetricsKubernetesStack: rewrite(i.VictoriaMetricsKubernetesStack), Cloud: rewrite(i.Cloud),
		Finish: rewrite(i.Finish), Certs: rewrite(i.Certs), CloudDesktopFrontend: rewrite(i.CloudDesktopFrontend),
		CloudUserController: rewrite(i.CloudUserController), CloudTerminalController: rewrite(i.CloudTerminalController),
		CloudAppController: rewrite(i.CloudAppController), CloudResourcesController: rewrite(i.CloudResourcesController),
		CloudAccountController: rewrite(i.CloudAccountController), CloudAccountService: rewrite(i.CloudAccountService),
		CloudLicenseController: rewrite(i.CloudLicenseController), CloudJobInitController: rewrite(i.CloudJobInitController),
		CloudJobHeartbeatController: rewrite(i.CloudJobHeartbeatController), CloudApplaunchpadFrontend: rewrite(i.CloudApplaunchpadFrontend),
		CloudTerminalFrontend: rewrite(i.CloudTerminalFrontend), CloudDBProviderFrontend: rewrite(i.CloudDBProviderFrontend),
		CloudCostCenterFrontend: rewrite(i.CloudCostCenterFrontend), CloudTemplateFrontend: rewrite(i.CloudTemplateFrontend),
		CloudLicenseFrontend: rewrite(i.CloudLicenseFrontend), CloudDatabaseService: rewrite(i.CloudDatabaseService),
		CloudLaunchpadService: rewrite(i.CloudLaunchpadService),
	}
}

type Command struct {
	Name          string
	Args          []string
	Dir           string
	SensitiveArgs bool
}

func (c Command) String() string {
	parts := make([]string, 0, len(c.Args)+1)
	parts = append(parts, c.Name)
	for _, arg := range c.Args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func (c Command) RedactedString() string {
	args := append([]string(nil), c.Args...)
	if c.SensitiveArgs && len(args) > 0 {
		args[len(args)-1] = "<redacted-package-cleanup-script>"
	}
	for index := range args {
		if args[index] == "--passwd" || args[index] == "--pk-passwd" || args[index] == "-p" || args[index] == "--password" {
			if index+1 < len(args) {
				args[index+1] = "<redacted>"
			}
			continue
		}
		if args[index] == "--env" && index+1 < len(args) {
			args[index+1] = redactEnv(args[index+1])
		}
		if args[index] == "--build-arg" && index+1 < len(args) {
			args[index+1] = redactEnv(args[index+1])
		}
	}
	return (Command{Name: c.Name, Args: args}).String()
}

func shellQuote(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return strings.ContainsRune(" \t\n'\"\\$;&|<>()[{}]", r)
	}) == -1 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func redactEnv(value string) string {
	key, _, _ := strings.Cut(value, "=")
	upper := strings.ToUpper(key)
	if strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "JWT") || strings.Contains(upper, "SALT") || strings.Contains(upper, "TOKEN") || strings.Contains(upper, "URI") || strings.HasSuffix(upper, "_SECRET") || strings.Contains(upper, "PRIVATE_KEY") {
		return key + "=<redacted>"
	}
	return value
}

type Runner interface {
	Run(context.Context, Command) error
	Output(context.Context, Command) ([]byte, error)
}

type CommandRunner struct {
	SealosPath string
	Stdout     io.Writer
	Stderr     io.Writer
}

func NewCommandRunner(stdout, stderr io.Writer) (*CommandRunner, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve current sealos executable: %w", err)
	}
	return &CommandRunner{SealosPath: path, Stdout: stdout, Stderr: stderr}, nil
}

func (r *CommandRunner) command(ctx context.Context, command Command) *osExec.Cmd {
	name := command.Name
	if name == "sealos" {
		name = r.SealosPath
	}
	cmd := osExec.CommandContext(ctx, name, command.Args...)
	cmd.Dir = command.Dir
	cmd.Stdout = r.Stdout
	cmd.Stderr = r.Stderr
	cmd.Stdin = os.Stdin
	return cmd
}

func (r *CommandRunner) Run(ctx context.Context, command Command) error {
	return r.command(ctx, command).Run()
}

func (r *CommandRunner) Output(ctx context.Context, command Command) ([]byte, error) {
	cmd := r.command(ctx, command)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.CombinedOutput()
}

type Installer struct {
	Config       Config
	Runner       Runner
	Stdout       io.Writer
	Log          io.Writer
	cleanupHooks map[string]cleanupHookArtifact
	journal      *installJournal
}

type cleanupHookArtifact struct {
	Path   string
	Script []byte
}

func (i *Installer) capturePackageCleanupHook(ctx context.Context, image string) error {
	if i.Config.DryRun || strings.TrimSpace(image) == "" {
		return nil
	}
	output, err := i.Runner.Output(ctx, Command{Name: "sealos", Args: []string{"inspect", "--type", "image", image}})
	if err != nil {
		return fmt.Errorf("inspect package image %s: %w", image, err)
	}
	if len(strings.TrimSpace(string(output))) == 0 {
		return nil
	}
	var inspected struct {
		OCIv1 *struct {
			Config struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
		} `json:"OCIv1"`
	}
	if err := json.Unmarshal(output, &inspected); err != nil {
		return fmt.Errorf("decode package image %s metadata: %w", image, err)
	}
	if inspected.OCIv1 == nil {
		return nil
	}
	hookPath := strings.TrimSpace(inspected.OCIv1.Config.Labels[distribution.PackageCleanupLabel])
	if hookPath == "" {
		return nil
	}
	if err := distribution.ValidateCleanupPath(hookPath); err != nil {
		return fmt.Errorf("package image %s cleanup hook: %w", image, err)
	}

	digest := sha256.Sum256([]byte(image))
	container := "sealos-package-clean-" + hex.EncodeToString(digest[:8])
	if err := i.run(ctx, Command{Name: "sealos", Args: []string{"create", "--cluster", container, image}}); err != nil {
		return fmt.Errorf("create package image %s for cleanup extraction: %w", image, err)
	}
	defer func() {
		_ = i.run(ctx, Command{Name: "sealos", Args: []string{"umount", container}})
		_ = i.run(ctx, Command{Name: "sealos", Args: []string{"rm", container}})
	}()
	mountOutput, err := i.Runner.Output(ctx, Command{Name: "sealos", Args: []string{"mount", "--json", container}})
	if err != nil {
		return fmt.Errorf("mount package image %s for cleanup extraction: %w", image, err)
	}
	var mounts []struct {
		MountPoint string `json:"mountPoint"`
	}
	if err := json.Unmarshal(mountOutput, &mounts); err != nil {
		return fmt.Errorf("decode package image %s mount point: %w", image, err)
	}
	if len(mounts) != 1 || strings.TrimSpace(mounts[0].MountPoint) == "" {
		return fmt.Errorf("package image %s did not produce one mount point", image)
	}
	root := filepath.Clean(mounts[0].MountPoint)
	scriptPath := filepath.Join(root, strings.TrimPrefix(hookPath, string(filepath.Separator)))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve package image %s mount point: %w", image, err)
	}
	resolvedScript, err := filepath.EvalSymlinks(scriptPath)
	if err != nil {
		return fmt.Errorf("resolve package cleanup hook %s: %w", hookPath, err)
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedScript)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("package cleanup hook %s escapes the image rootfs", hookPath)
	}
	info, err := os.Stat(scriptPath)
	if err != nil {
		return fmt.Errorf("stat package cleanup hook %s: %w", hookPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("package cleanup hook %s is not a regular file", hookPath)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("package cleanup hook %s is not executable", hookPath)
	}
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		return fmt.Errorf("read package cleanup hook %s: %w", hookPath, err)
	}
	if i.cleanupHooks == nil {
		i.cleanupHooks = make(map[string]cleanupHookArtifact)
	}
	i.cleanupHooks[image] = cleanupHookArtifact{Path: hookPath, Script: append([]byte(nil), script...)}
	return nil
}

func (i *Installer) imageHasPackageInit(ctx context.Context, image string) (bool, error) {
	if i.Config.DryRun {
		return false, nil
	}
	output, err := i.Runner.Output(ctx, Command{Name: "sealos", Args: []string{"inspect", "--type", "image", image}})
	if err != nil {
		return false, fmt.Errorf("inspect package image %s: %w", image, err)
	}
	if len(strings.TrimSpace(string(output))) == 0 {
		return false, nil
	}
	var inspected struct {
		OCIv1 *struct {
			Config struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
		} `json:"OCIv1"`
	}
	if err := json.Unmarshal(output, &inspected); err != nil {
		return false, fmt.Errorf("decode package image %s metadata: %w", image, err)
	}
	return inspected.OCIv1 != nil && strings.TrimSpace(inspected.OCIv1.Config.Labels[distribution.PackageInitLabel]) != "", nil
}

func (i *Installer) cleanupArtifactForImage(image string) (cleanupHookArtifact, bool) {
	if i == nil || len(i.cleanupHooks) == 0 {
		return cleanupHookArtifact{}, false
	}
	if artifact, ok := i.cleanupHooks[image]; ok {
		return artifact, true
	}
	if strings.HasPrefix(image, "ghcr.io/") {
		artifact, ok := i.cleanupHooks["ghcr.dockerproxy.net/"+strings.TrimPrefix(image, "ghcr.io/")]
		return artifact, ok
	}
	return cleanupHookArtifact{}, false
}

func (i *Installer) Install(ctx context.Context, manifest *distribution.Manifest) error {
	if err := i.Config.ValidateForManifest(manifest); err != nil {
		return err
	}
	if i.Runner == nil {
		return errors.New("installer command runner is nil")
	}
	if i.Stdout == nil {
		i.Stdout = io.Discard
	}
	workDir := i.Config.ConfigDir
	if _, err := os.Stat(workDir); errors.Is(err, os.ErrNotExist) {
		workDir = os.TempDir()
	}
	// The target and the package plan are recorded before anything runs, so a
	// failed installation can be reset and resumed.
	unlock, err := i.beginInstall(ctx, manifest)
	if err != nil {
		return err
	}
	defer unlock()
	if i.journal != nil {
		defer func() { i.journal = nil }()
	}
	if manifest != nil && manifest.Name != "cloud" {
		if err := i.installBootstrap(ctx, manifest, workDir); err != nil {
			return err
		}
		return i.finishInstall(ctx, manifest)
	}
	images, resolved, buildPlans, err := resolveImagesWithPackages(manifest, distribution.ResolveOptions{
		Mode:          i.Config.PackageMode,
		SourceRoot:    i.Config.SourceRoot,
		BuildCacheDir: i.Config.BuildCache,
		WorkDir:       workDir,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(i.Config.CiliumVersion) == "" {
		for _, pkg := range manifest.Packages {
			if pkg.Name() == "cilium" {
				i.Config.CiliumVersion = pkg.Version()
				break
			}
		}
	}
	if !i.Config.DryRun {
		if err := os.MkdirAll(i.Config.ConfigDir, 0o700); err != nil {
			return fmt.Errorf("create installer config directory: %w", err)
		}
	}
	for index := range buildPlans {
		if err := i.runBuildPlan(ctx, buildPlans[index]); err != nil {
			return err
		}
	}

	if i.Config.Proxy && i.Config.PackageMode == distribution.ResolveRemote {
		images = images.RewriteProxy()
		for index := range resolved {
			resolved[index].Image = rewriteProxyImage(resolved[index].Image)
		}
	}
	i.indexPackages(resolved)
	installed, ready := i.clusterStatus(ctx)
	ciliumReady := installed && i.ciliumStatus(ctx)
	i.info("Starting Sealos Cloud installation for %s", manifest.Ref())
	i.info("Kubernetes installed=%t ready=%t Cilium ready=%t", installed, ready, ciliumReady)

	for _, image := range []string{images.Kubernetes, images.Cilium, images.CertManager, images.Helm, images.OpenEBS, images.Higress, images.KubeBlocks, images.Cockroach, images.MetricsServer, images.VictoriaMetricsKubernetesStack, images.Cloud, images.Finish, images.Certs} {
		if err := i.run(ctx, Command{Name: "sealos", Args: []string{"pull", "-q", image}}); err != nil {
			return err
		}
		if err := i.capturePackageCleanupHook(ctx, image); err != nil {
			return err
		}
	}

	if !installed {
		if err := i.prepareClusterBootstrap(ctx); err != nil {
			return err
		}
		if err := i.runJournaled(ctx, images.Kubernetes, i.kubernetesCommand(images.Kubernetes)); err != nil {
			return err
		}
	}
	if err := i.ensureServiceNodePortRange(ctx); err != nil {
		return err
	}
	if err := i.runJournaled(ctx, images.Helm, i.runImage(images.Helm)); err != nil {
		return err
	}
	if err := i.prepareCloudRuntimeConfig(ctx); err != nil {
		return err
	}
	if !ciliumReady {
		if err := i.runJournaled(ctx, images.Cilium, i.ciliumCommand(images.Cilium)); err != nil {
			return err
		}
		if !i.Config.DryRun {
			if err := i.waitCiliumReady(ctx); err != nil {
				return err
			}
		}
	}
	if !ready && !i.Config.DryRun {
		if err := i.waitClusterReady(ctx); err != nil {
			return err
		}
	}
	for _, command := range []Command{
		i.runImage(images.CertManager),
		i.imageWithEnv(images.OpenEBS, "OPENEBS_STORAGE_PREFIX", i.cloudOpenEBSStoragePrefix()),
		i.runImage(images.MetricsServer),
		i.runImage(images.Cockroach),
		i.runImage(images.VictoriaMetricsKubernetesStack),
		i.imageWithEnvs(images.Higress, map[string]string{"SEALOS_CLOUD_PORT": strconv.Itoa(int(i.Config.CloudPort)), "SEALOS_CLOUD_DOMAIN": i.Config.CloudDomain}),
		i.runImage(images.KubeBlocks),
	} {
		if err := i.runJournaled(ctx, commandImage(command), command); err != nil {
			return err
		}
	}
	if err := i.runJournaled(ctx, images.Cloud, i.imageWithEnvs(images.Cloud, map[string]string{
		"SEALOS_CLOUD_DIR":    i.Config.ConfigDir,
		"SEALOS_CLOUD_DOMAIN": i.Config.CloudDomain,
		"SEALOS_CLOUD_PORT":   strconv.Itoa(int(i.Config.CloudPort)),
	})); err != nil {
		return err
	}
	certEnv := map[string]string{}
	switch {
	case i.Config.EnableACME:
		certEnv["SEALOS_CLOUD_CERT_MODE"] = "acmedns"
	case i.Config.CertPath != "":
		certEnv["SEALOS_CLOUD_CERT_MODE"] = "https"
		certEnv["SEALOS_CLOUD_CERT_CRT_PATH"] = i.Config.CertPath
		certEnv["SEALOS_CLOUD_CERT_KEY_PATH"] = i.Config.KeyPath
	default:
		certEnv["SEALOS_CLOUD_CERT_MODE"] = "self-signed"
	}
	if err := i.runJournaled(ctx, images.Certs, i.imageWithEnvs(images.Certs, certEnv)); err != nil {
		return err
	}

	cloudConfig, err := i.cloudConfig(ctx)
	if err != nil {
		return err
	}
	if err := i.runCloud(ctx, images, cloudConfig); err != nil {
		return err
	}
	if err := i.runJournaled(ctx, images.Finish, i.runImage(images.Finish)); err != nil {
		return err
	}
	return i.finishInstall(ctx, manifest)
}

// Reset executes package-owned cleanup hooks in reverse dependency order. A
// distribution reset deliberately does not delegate to the legacy reset
// command: containerd, registry, Kubernetes, and application packages own
// their cleanup behavior through their package images.
func (i *Installer) Reset(ctx context.Context, clusterName string) error {
	if err := i.Config.ValidateReset(); err != nil {
		return err
	}
	if i.Runner == nil {
		return errors.New("installer command runner is nil")
	}
	if i.Stdout == nil {
		i.Stdout = io.Discard
	}
	store, err := i.stateStore()
	if err != nil {
		return err
	}
	state, err := store.Load()
	if err != nil {
		return fmt.Errorf("load package state for reset: %w", err)
	}
	ordered, err := distribution.OrderInstalledPackages(state.Packages)
	if err != nil {
		return err
	}
	if i.Config.DryRun {
		for index := len(ordered) - 1; index >= 0; index-- {
			pkg := ordered[index]
			if pkg.Cleanup != nil && !pkg.CleanupDone {
				i.info("Would clean package %s on masters and workers", pkg.Ref())
			}
		}
		return nil
	}
	unlock, err := store.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	var cleanupErrors []error
	for index := len(ordered) - 1; index >= 0; index-- {
		pkg := ordered[index]
		if pkg.Cleanup == nil || pkg.CleanupDone {
			continue
		}
		script, readErr := store.ReadCleanupArtifact(*pkg.Cleanup)
		if readErr != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("cleanup package %s: %w", pkg.Ref(), readErr))
			continue
		}
		if err := i.run(ctx, i.packageCleanupCommand(clusterName, pkg, script)); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("cleanup package %s: %w", pkg.Ref(), err))
			continue
		}
		for stateIndex := range state.Packages {
			if state.Packages[stateIndex].Ref() == pkg.Ref() {
				state.Packages[stateIndex].CleanupDone = true
				break
			}
		}
		if err := store.Save(state); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("save package cleanup state after %s: %w", pkg.Ref(), err))
		}
	}
	if len(cleanupErrors) > 0 {
		return errors.Join(cleanupErrors...)
	}
	return nil
}

func (i *Installer) packageCleanupCommand(clusterName string, pkg distribution.InstalledPackage, script []byte) Command {
	encoded := base64.StdEncoding.EncodeToString(script)
	temporary := "$(mktemp -d /tmp/sealos-package-clean.XXXXXX)"
	remoteScript := fmt.Sprintf("set -eu; tmpdir=%s; tmp=\"$tmpdir/hook.sh\"; trap 'rm -rf -- \"$tmpdir\"' EXIT; printf '%%s' '%s' | base64 -d > \"$tmp\"; chmod 700 \"$tmp\"; (cd \"$tmpdir\" && env SEALOS_PACKAGE_NAME=%s SEALOS_PACKAGE_VERSION=%s SEALOS_CLUSTER_NAME=%s \"$tmp\")", temporary, encoded, shellQuote(pkg.Name), shellQuote(pkg.Version), shellQuote(clusterName))
	args := []string{"exec", "--cluster", clusterName}
	appendArg := func(name, value string) {
		if strings.TrimSpace(value) != "" {
			args = append(args, name, value)
		}
	}
	appendArg("--user", i.Config.User)
	appendArg("--passwd", i.Config.SSHPassword)
	appendArg("--pk", i.Config.SSHKey)
	appendArg("--pk-passwd", i.Config.SSHKeyPasswd)
	if i.Config.SSHPort != 0 {
		args = append(args, "--port", strconv.Itoa(int(i.Config.SSHPort)))
	}
	targets := make([]string, 0, 2)
	for _, value := range []string{i.Config.Masters, i.Config.Nodes} {
		for _, target := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		}) {
			target = strings.TrimSpace(target)
			if target != "" && !containsString(targets, target) {
				targets = append(targets, target)
			}
		}
	}
	args = append(args, "--ips", strings.Join(targets, ","), "--capture-output", remoteScript)
	return Command{Name: "sealos", Args: args, SensitiveArgs: true}
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func (i *Installer) installBootstrap(ctx context.Context, manifest *distribution.Manifest, workDir string) error {
	resolved, err := distribution.ResolvePackages(manifest, distribution.ResolveOptions{
		Mode:          i.Config.PackageMode,
		SourceRoot:    i.Config.SourceRoot,
		BuildCacheDir: i.Config.BuildCache,
		WorkDir:       workDir,
	})
	if err != nil {
		return err
	}
	if i.Config.Proxy && i.Config.PackageMode == distribution.ResolveRemote {
		for index := range resolved {
			resolved[index].Image = rewriteProxyImage(resolved[index].Image)
		}
	}
	i.indexPackages(resolved)
	buildPlans := make([]distribution.BuildPlan, 0, len(resolved))
	images := make(map[string]string, len(resolved))
	for _, item := range resolved {
		if item.Package.Name == "cilium" {
			continue
		}
		if item.Build != nil {
			buildPlans = append(buildPlans, *item.Build)
		}
		if _, exists := images[item.Package.Name]; exists {
			return fmt.Errorf("distribution %s contains duplicate package name %q", manifest.Ref(), item.Package.Name)
		}
		images[item.Package.Name] = item.Image
	}
	kubernetesImage := images["kubernetes"]
	cilium, err := selectCiliumPackage(resolved, i.Config.CiliumVersion)
	if kubernetesImage == "" || err != nil {
		if err != nil {
			return fmt.Errorf("resolve Cilium package for distribution %s: %w", manifest.Ref(), err)
		}
		return fmt.Errorf("distribution %s could not resolve Kubernetes and Cilium images", manifest.Ref())
	}
	if strings.TrimSpace(i.Config.CiliumVersion) == "" {
		i.Config.CiliumVersion = cilium.Package.Version
	}
	ciliumImage := cilium.Image
	if cilium.Build != nil {
		buildPlans = append(buildPlans, *cilium.Build)
	}
	for index := range buildPlans {
		if err := i.runBuildPlan(ctx, buildPlans[index]); err != nil {
			return err
		}
	}
	preinstalled, err := i.installPackageDependencies(ctx, resolved, "kubernetes")
	if err != nil {
		return err
	}

	installed, ready := i.clusterStatus(ctx)
	ciliumReady := installed && i.ciliumStatus(ctx)
	i.info("Starting distribution bootstrap for %s", manifest.Ref())
	i.info("Kubernetes installed=%t ready=%t Cilium ready=%t", installed, ready, ciliumReady)
	if !installed {
		if err := i.prepareClusterBootstrap(ctx); err != nil {
			return err
		}
	}
	if err := i.pullImage(ctx, kubernetesImage, ""); err != nil {
		return err
	}
	if err := i.capturePackageCleanupHook(ctx, kubernetesImage); err != nil {
		return err
	}
	if !installed {
		packageImage, err := i.imageHasPackageInit(ctx, kubernetesImage)
		if err != nil {
			return err
		}
		if err := i.startPackage(kubernetesImage); err != nil {
			return err
		}
		var initErr error
		if packageImage {
			if err := i.run(ctx, i.kubernetesPackageCommand(kubernetesImage)); err != nil {
				initErr = fmt.Errorf("initialize Kubernetes package %s: %w", kubernetesImage, err)
			}
		}
		if initErr == nil {
			initErr = i.run(ctx, i.kubernetesCommand(kubernetesImage))
		}
		if initErr != nil {
			return i.failPackage(kubernetesImage, initErr)
		}
		if err := i.donePackage(kubernetesImage); err != nil {
			return err
		}
	}
	i.cleanupImage(ctx, kubernetesImage)
	if err := i.ensureServiceNodePortRange(ctx); err != nil {
		return err
	}
	if err := i.prepareCloudRuntimeConfig(ctx); err != nil {
		return err
	}
	if err := i.installCiliumDependencies(ctx, resolved, preinstalled); err != nil {
		return err
	}
	if err := i.pullImage(ctx, ciliumImage, ""); err != nil {
		return err
	}
	if err := i.capturePackageCleanupHook(ctx, ciliumImage); err != nil {
		return err
	}
	if !ciliumReady {
		if !i.Config.DryRun {
			if err := i.waitKubernetesAPI(ctx); err != nil {
				return err
			}
		}
		packageImage, err := i.imageHasPackageInit(ctx, ciliumImage)
		if err != nil {
			return err
		}
		command := i.ciliumCommand(ciliumImage)
		if packageImage {
			command = i.ciliumPackageCommand(ciliumImage)
		}
		if err := i.runJournaled(ctx, ciliumImage, command); err != nil {
			return err
		}
		if !i.Config.DryRun {
			if err := i.waitCiliumReady(ctx); err != nil {
				return fmt.Errorf("wait for Cilium package readiness: %w", err)
			}
		}
	}
	i.cleanupImage(ctx, ciliumImage)
	if !ready && !i.Config.DryRun {
		if err := i.waitClusterReady(ctx); err != nil {
			return err
		}
	}
	for _, item := range resolved {
		if item.Package.Name != "cilium" || item.Image == ciliumImage {
			continue
		}
		if err := i.pullImage(ctx, item.Image, ""); err != nil {
			return err
		}
		if err := i.capturePackageCleanupHook(ctx, item.Image); err != nil {
			return err
		}
		i.cleanupImage(ctx, item.Image)
	}
	if err := i.ensurePlatformNamespaces(ctx); err != nil {
		return err
	}
	if err := i.installDistributionPackages(ctx, resolved, preinstalled); err != nil {
		return err
	}
	i.info("Distribution installation completed with all packages processed")
	return nil
}

func (i *Installer) installPackageDependencies(ctx context.Context, resolved []distribution.ResolvedPackage, targetName string) (map[string]bool, error) {
	target := ""
	for _, item := range resolved {
		if item.Package.Name == targetName {
			if target != "" {
				return nil, fmt.Errorf("distribution contains multiple %s packages", targetName)
			}
			target = item.Package.Ref()
		}
	}
	if target == "" {
		return nil, fmt.Errorf("distribution is missing package %q", targetName)
	}

	needed, err := packageDependencyClosure(resolved, target)
	if err != nil {
		return nil, err
	}
	installed, err := i.recordedPackagesByName()
	if err != nil {
		return nil, err
	}
	for _, item := range resolved {
		if !needed[item.Package.Ref()] {
			continue
		}
		if item.Package.Name == "cilium" {
			return nil, fmt.Errorf("package %s cannot be a Kubernetes prerequisite", item.Package.Ref())
		}
		recorded, found := installed[item.Package.Name]
		if found && satisfiesPackage(recorded, distribution.InstalledPackage{Fingerprint: item.Package.Fingerprint()}) {
			// Infrastructure inits rewrite systemd units and reload the manager.
			// Re-running them on an already installed target is redundant and
			// has been observed to crash PID 1 on Ubuntu 24.04 (systemd 255).
			i.info("Skipping package dependency %s: already installed", item.Package.Ref())
			continue
		}
		if err := i.retryIncompleteInit(recorded, found); err != nil {
			return nil, err
		}
		if err := i.runPackage(ctx, i.systemPackageCommand(item.Image)); err != nil {
			return nil, fmt.Errorf("install package dependency %s: %w", item.Package.Ref(), err)
		}
	}
	return needed, nil
}

// packageDependencyClosure returns the transitive dependencies of target,
// keyed by package ref. target itself is not part of the set.
func packageDependencyClosure(resolved []distribution.ResolvedPackage, target string) (map[string]bool, error) {
	byRef := make(map[string]distribution.ResolvedPackage, len(resolved))
	for _, item := range resolved {
		byRef[item.Package.Ref()] = item
	}
	if _, ok := byRef[target]; !ok {
		return nil, fmt.Errorf("distribution is missing package %q", target)
	}

	needed := make(map[string]bool)
	visiting := make(map[string]bool)
	var visit func(string) error
	visit = func(ref string) error {
		if visiting[ref] {
			return fmt.Errorf("package dependency cycle detected while installing %s", ref)
		}
		item, ok := byRef[ref]
		if !ok {
			return fmt.Errorf("package %s depends on missing package %q", target, ref)
		}
		if needed[ref] {
			return nil
		}
		visiting[ref] = true
		if len(item.Dependencies) == 0 && len(item.Package.DependsOn) > 0 {
			return fmt.Errorf("package %s has unresolved dependencies", item.Package.Ref())
		}
		for _, dependency := range item.Dependencies {
			if err := visit(dependency); err != nil {
				return err
			}
			needed[dependency] = true
		}
		delete(visiting, ref)
		return nil
	}
	if err := visit(target); err != nil {
		return nil, err
	}
	delete(needed, target)
	return needed, nil
}

// ciliumInitPrerequisites lists the packages the Cilium init hook needs on
// the master even when the Cilium package metadata does not declare them. The
// Cilium hook renders its chart with the Helm CLI, which the helm package
// provides, and the bootstrap runs Cilium before the generic add-on loop.
var ciliumInitPrerequisites = []string{"helm"}

// installCiliumDependencies installs the packages Cilium depends on that are
// not part of the node runtime stack, such as the helm package, plus the
// implicit prerequisites in ciliumInitPrerequisites. The bootstrap runs Cilium
// right after Kubernetes and before the generic add-on loop, so these
// dependencies have to be in place by then. Kubernetes and the runtime
// packages installPackageDependencies already handled are skipped; everything
// this function installs (or finds recorded with the same fingerprint) is
// added to preinstalled so the add-on loop does not run it again.
func (i *Installer) installCiliumDependencies(ctx context.Context, resolved []distribution.ResolvedPackage, preinstalled map[string]bool) error {
	cilium, err := selectCiliumPackage(resolved, i.Config.CiliumVersion)
	if err != nil {
		return fmt.Errorf("resolve Cilium package for distribution: %w", err)
	}
	needed, err := packageDependencyClosure(resolved, cilium.Package.Ref())
	if err != nil {
		return err
	}
	for _, item := range resolved {
		if !containsString(ciliumInitPrerequisites, item.Package.Name) {
			continue
		}
		prerequisites, err := packageDependencyClosure(resolved, item.Package.Ref())
		if err != nil {
			return err
		}
		for ref := range prerequisites {
			needed[ref] = true
		}
		needed[item.Package.Ref()] = true
	}
	if len(needed) == 0 {
		return nil
	}
	installed, err := i.recordedPackagesByName()
	if err != nil {
		return err
	}
	for _, item := range resolved {
		ref := item.Package.Ref()
		if !needed[ref] || preinstalled[ref] || item.Package.Name == "kubernetes" {
			continue
		}
		if recorded, found := installed[item.Package.Name]; found && satisfiesPackage(recorded, distribution.InstalledPackage{Fingerprint: item.Package.Fingerprint()}) {
			i.info("Skipping package %s: already installed", ref)
			preinstalled[ref] = true
			continue
		}
		if err := i.installAddonPackage(ctx, item); err != nil {
			return err
		}
		preinstalled[ref] = true
	}
	return nil
}

// installAddonPackage runs one add-on package image through the package
// lifecycle with the environment the bootstrap passes to it.
func (i *Installer) installAddonPackage(ctx context.Context, item distribution.ResolvedPackage) error {
	name := item.Package.Name
	if err := i.runDistributionPackage(ctx, name, item.Image, distributionPackageEnv(i.Config, name)); err != nil {
		return fmt.Errorf("install package %s: %w", item.Package.Ref(), err)
	}
	if name == "sealos-oss" {
		if err := i.waitForConfigMap(ctx, "sealos-config", "sealos-system"); err != nil {
			return err
		}
	}
	return nil
}

// distributionPackageEnv returns the environment the bootstrap passes to an
// add-on package image.
func distributionPackageEnv(cfg Config, name string) map[string]string {
	env := map[string]string{}
	if name == "sealos-oss" {
		env["SEALOS_V2_SERVICE_NODEPORT_RANGE"] = cfg.ServiceNodePortRange
	}
	if name == "openebs" {
		maps.Copy(env, openebsPackageEnv(cfg))
	}
	return env
}

func (i *Installer) prepareCloudRuntimeConfig(ctx context.Context) error {
	if i.Config.DryRun {
		return nil
	}
	if err := i.run(ctx, i.cloudRuntimeConfigCommand()); err != nil {
		return fmt.Errorf("prepare cloud runtime configuration: %w", err)
	}
	return nil
}

func (i *Installer) cloudRuntimeConfigCommand() Command {
	tools := base64.StdEncoding.EncodeToString(i.cloudRuntimeToolsContent())
	values := base64.StdEncoding.EncodeToString([]byte(i.cloudRuntimeValues()))
	script := fmt.Sprintf(`set -eu
root=%s
tools_tmp=$(mktemp)
values_tmp=$(mktemp)
trap 'rm -f "$tools_tmp" "$values_tmp"' EXIT
mkdir -p "$root/scripts" "$root/values" "$root/bin"
printf '%%s' '%s' | base64 -d > "$tools_tmp"
printf '%%s' '%s' | base64 -d > "$values_tmp"
chmod 0755 "$tools_tmp"
chmod 0644 "$values_tmp"
mv "$tools_tmp" "$root/scripts/tools.sh"
mv "$values_tmp" "$root/values/global.yaml"
if [ ! -x "$root/bin/yq" ] && command -v yq >/dev/null 2>&1; then
  ln -s "$(command -v yq)" "$root/bin/yq"
fi`, shellQuote(cloudRuntimeRoot), tools, values)
	args := i.withCluster([]string{"exec"})
	args = append(args, "--roles", "master", script)
	return Command{Name: "sealos", Args: args}
}

func (i *Installer) cloudRuntimeToolsContent() []byte {
	candidates := make([]string, 0, 2)
	if strings.TrimSpace(i.Config.ConfigDir) != "" {
		candidates = append(candidates, filepath.Join(i.Config.ConfigDir, "scripts", "tools.sh"))
	}
	candidates = append(candidates, filepath.Join(cloudRuntimeRoot, "scripts", "tools.sh"))
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			return data
		}
	}
	return []byte(cloudRuntimeTools)
}

func (i *Installer) cloudRuntimeValues() string {
	return fmt.Sprintf(`global:
  http:
    domain: %s
    httpsPort: %d
    httpPort: 80
    disableHttps: false
  cluster:
    podCIDR: %s
    serviceCIDR: %s
    serviceNodePortRange: %s
    maxPods: %d
  network:
    cilium:
      version: %s
      maskSize: %s
      native: false
  os:
    isKylinV10: false
`, yamlString(i.Config.CloudDomain), i.Config.CloudPort, yamlString(i.Config.PodCIDR), yamlString(i.Config.ServiceCIDR), yamlString(i.Config.ServiceNodePortRange), i.Config.MaxPods, yamlString(i.Config.CiliumVersion), yamlString(i.Config.CiliumMaskSize))
}

func yamlString(value string) string {
	return strconv.Quote(value)
}

func selectCiliumImage(resolved []distribution.ResolvedPackage, version string) (string, error) {
	item, err := selectCiliumPackage(resolved, version)
	if err != nil {
		return "", err
	}
	return item.Image, nil
}

func selectCiliumPackage(resolved []distribution.ResolvedPackage, version string) (distribution.ResolvedPackage, error) {
	version = strings.TrimSpace(version)
	available := make([]string, 0)
	for _, item := range resolved {
		if item.Package.Name != "cilium" {
			continue
		}
		available = append(available, item.Package.Version)
		if version == "" || item.Package.Version == version {
			return item, nil
		}
	}
	if version == "" {
		return distribution.ResolvedPackage{}, errors.New("package is missing")
	}
	if len(available) == 0 {
		return distribution.ResolvedPackage{}, fmt.Errorf("package is missing (requested version %q)", version)
	}
	return distribution.ResolvedPackage{}, fmt.Errorf("version %q is unavailable (available: %s)", version, strings.Join(available, ", "))
}

func (i *Installer) installDistributionPackages(ctx context.Context, resolved []distribution.ResolvedPackage, preinstalled map[string]bool) error {
	images := make(map[string]string, len(resolved))
	for _, item := range resolved {
		if item.Package.Name == "kubernetes" || item.Package.Name == "cilium" {
			continue
		}
		if _, exists := images[item.Package.Name]; exists {
			return fmt.Errorf("distribution contains duplicate package name %q", item.Package.Name)
		}
		images[item.Package.Name] = item.Image
	}
	if images["sealos-cloud-desktop-frontend"] != "" {
		for _, name := range []string{
			"sealos-cloud-desktop-frontend",
			"sealos-cloud-user-controller",
			"sealos-cloud-terminal-controller",
			"sealos-cloud-app-controller",
			"sealos-cloud-resources-controller",
			"sealos-cloud-account-controller",
			"sealos-cloud-account-service",
			"sealos-cloud-license-controller",
			"sealos-cloud-job-init-controller",
			"sealos-cloud-job-heartbeat-controller",
			"sealos-cloud-applaunchpad-frontend",
			"sealos-cloud-terminal-frontend",
			"sealos-cloud-dbprovider-frontend",
			"sealos-cloud-costcenter-frontend",
			"sealos-cloud-template-frontend",
			"sealos-cloud-license-frontend",
			"sealos-cloud-database-service",
			"sealos-cloud-launchpad-service",
			"sealos-cloud-admission-webhook",
			"sealos-cloud-node-controller",
			"sealos-cloud-vlogs-service",
		} {
			if strings.TrimSpace(images[name]) == "" {
				return fmt.Errorf("distribution is missing Cloud package %q", name)
			}
		}
	}

	installed, err := i.recordedPackagesByName()
	if err != nil {
		return err
	}
	for _, item := range resolved {
		name := item.Package.Name
		if name == "kubernetes" || name == "cilium" || isCloudPackage(name) {
			continue
		}
		if preinstalled[item.Package.Ref()] {
			continue
		}
		if recorded, ok := installed[name]; ok && satisfiesPackage(recorded, distribution.InstalledPackage{Fingerprint: item.Package.Fingerprint()}) {
			i.info("Skipping package %s: already installed", item.Package.Ref())
			if name == "sealos-oss" {
				if err := i.waitForConfigMap(ctx, "sealos-config", "sealos-system"); err != nil {
					return err
				}
			}
			continue
		}
		if err := i.installAddonPackage(ctx, item); err != nil {
			return err
		}
	}

	if images["sealos-cloud-desktop-frontend"] == "" {
		return nil
	}
	cloudImages := Images{
		CloudDesktopFrontend:        images["sealos-cloud-desktop-frontend"],
		CloudUserController:         images["sealos-cloud-user-controller"],
		CloudTerminalController:     images["sealos-cloud-terminal-controller"],
		CloudAppController:          images["sealos-cloud-app-controller"],
		CloudResourcesController:    images["sealos-cloud-resources-controller"],
		CloudAccountController:      images["sealos-cloud-account-controller"],
		CloudAccountService:         images["sealos-cloud-account-service"],
		CloudLicenseController:      images["sealos-cloud-license-controller"],
		CloudJobInitController:      images["sealos-cloud-job-init-controller"],
		CloudJobHeartbeatController: images["sealos-cloud-job-heartbeat-controller"],
		CloudApplaunchpadFrontend:   images["sealos-cloud-applaunchpad-frontend"],
		CloudTerminalFrontend:       images["sealos-cloud-terminal-frontend"],
		CloudDBProviderFrontend:     images["sealos-cloud-dbprovider-frontend"],
		CloudCostCenterFrontend:     images["sealos-cloud-costcenter-frontend"],
		CloudTemplateFrontend:       images["sealos-cloud-template-frontend"],
		CloudLicenseFrontend:        images["sealos-cloud-license-frontend"],
		CloudDatabaseService:        images["sealos-cloud-database-service"],
		CloudLaunchpadService:       images["sealos-cloud-launchpad-service"],
		CloudAdmissionWebhook:       images["sealos-cloud-admission-webhook"],
		CloudNodeController:         images["sealos-cloud-node-controller"],
		CloudVlogsService:           images["sealos-cloud-vlogs-service"],
	}
	config, err := i.cloudConfig(ctx)
	if err != nil {
		return err
	}
	if err := i.runCloudWithOptions(ctx, cloudImages, config, false); err != nil {
		return err
	}

	commands := []Command{}
	if cloudImages.CloudResourcesController != "" {
		resourceEnv := map[string]string{
			"MONGO_URI":         config.DatabaseMongo,
			"DEFAULT_NAMESPACE": "resources-system",
		}
		if !i.Config.DryRun {
			accessKey, secretKey, err := i.objectStorageCredentials(ctx)
			if err != nil {
				return err
			}
			resourceEnv["MINIO_AK"] = accessKey
			resourceEnv["MINIO_SK"] = secretKey
		}
		commands = append(commands, i.imageWithEnvs(cloudImages.CloudResourcesController, resourceEnv))
	}
	commands = append(commands,
		i.imageWithEnvs(cloudImages.CloudAdmissionWebhook, map[string]string{"cnameDomains": i.Config.CloudDomain, "cnameCheck": "false"}),
		i.runImage(cloudImages.CloudNodeController),
		i.imageWithEnvs(cloudImages.CloudAccountController, map[string]string{
			"MONGO_URI":              config.DatabaseMongo,
			"TRAFFIC_MONGO_URI":      config.DatabaseMongo,
			"cloudDomain":            config.CloudDomain,
			"cloudPort":              config.CloudPort,
			"DEFAULT_NAMESPACE":      "account-system",
			"GLOBAL_COCKROACH_URI":   config.DatabaseGlobalCockroach,
			"LOCAL_COCKROACH_URI":    config.DatabaseLocalCockroach,
			"LOCAL_REGION":           config.RegionUID,
			"ACCOUNT_API_JWT_SECRET": config.JWTInternal,
		}),
		i.runImage(cloudImages.CloudVlogsService),
	)
	for _, command := range commands {
		if commandImage(command) == "" {
			continue
		}
		if err := i.runPackage(ctx, command); err != nil {
			return err
		}
	}
	return nil
}

func isCloudPackage(name string) bool {
	return strings.HasPrefix(name, "sealos-cloud-")
}

// hashDirectory computes a deterministic SHA256 hash of a directory's contents.
// It includes relative file paths (sorted) and their contents, ignoring file
// metadata (permissions, timestamps) to produce reproducible cache keys.
func hashDirectory(dir string) (string, error) {
	return hashDirectoryExcluding(dir)
}

// hashDirectoryExcluding is hashDirectory skipping the given top-level entries
// of dir, such as VCS metadata or generated output.
func hashDirectoryExcluding(dir string, exclude ...string) (string, error) {
	skipped := make(map[string]struct{}, len(exclude))
	for _, entry := range exclude {
		skipped[entry] = struct{}{}
	}
	h := sha256.New()
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if _, skip := skipped[rel]; skip {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			_, _ = fmt.Fprintln(h, "dir:", rel)
			return nil
		}
		if d.Type().IsRegular() {
			_, _ = fmt.Fprintln(h, "file:", rel)
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := io.Copy(h, f); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return "", fmt.Errorf("hash directory %s: %w", dir, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// hashFile returns the SHA256 hash of a file's content.
func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("hash file %s: %w", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// isBuildCommand returns true when the command is a `sealos build` invocation.
func isBuildCommand(command Command) bool {
	return command.Name == "sealos" && len(command.Args) > 0 && command.Args[0] == "build"
}

// extractImageFromBuildArgs extracts the image tag from `sealos build -t <image> ...`.
func extractImageFromBuildArgs(args []string) (string, bool) {
	for i, arg := range args {
		if arg == "-t" && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(arg, "--tag") {
			parts := strings.SplitN(arg, "=", 2)
			if len(parts) == 2 && parts[1] != "" {
				return parts[1], true
			}
			if i+1 < len(args) {
				return args[i+1], true
			}
		}
	}
	return "", false
}

// buildCacheFilePath returns the cache file path for a given directory hash.
func buildCacheFilePath(cacheDir, hash string) string {
	return filepath.Join(cacheDir, hash+".tar")
}

// runBuildPlan executes the commands of a package build plan in order: the
// project image stages first, then the package image build. The temporary
// directories owned by the plan are removed when it returns.
func (i *Installer) runBuildPlan(ctx context.Context, plan distribution.BuildPlan) error {
	defer distribution.CleanupBuildPlan(&plan)
	if len(plan.ProjectImages) > 0 {
		images := make([]string, 0, len(plan.ProjectImages))
		for _, project := range plan.ProjectImages {
			images = append(images, project.Image)
		}
		i.info("Building %d project image(s) for %s: %s", len(images), plan.PackageRef, strings.Join(images, ", "))
	}
	// Hashes are memoized per plan because the package build shares the
	// project source inputs of the project builds that ran before it.
	hashes := newBuildCacheKeys()
	for _, command := range plan.Commands {
		cmd := Command{Name: command.Name, Args: command.Args, Dir: command.Dir}
		if !isBuildCommand(cmd) {
			if err := i.run(ctx, cmd); err != nil {
				return err
			}
			continue
		}
		key := ""
		keyErr := error(nil)
		if command.CacheKey != "" {
			key, keyErr = hashes.key(command)
			if keyErr != nil {
				// Never mix a stable key with the legacy context hash: build
				// without the cache instead. A dry run does not materialize
				// sources, so this is expected there and not worth a warning.
				if !i.Config.DryRun {
					i.info("Warning: could not resolve the build cache key for %s: %v; building without cache", plan.PackageRef, keyErr)
				}
			}
		}
		runBuild := func() error {
			if keyErr != nil {
				return i.run(ctx, cmd)
			}
			return i.cachedBuildCommand(ctx, plan, cmd, key)
		}
		if len(command.ChartImageTags) > 0 {
			i.info("Chart image tags for %s: %s", plan.PackageRef, distribution.FormatChartImageTags(command.ChartImageTags))
			if i.Config.DryRun || (keyErr == nil && i.buildCacheExists(key)) {
				if err := runBuild(); err != nil {
					return err
				}
				continue
			}
			restore, err := distribution.InjectChartImageTags(command.Dir, command.ChartImageTags)
			if err != nil {
				return fmt.Errorf("prepare chart image tags for %s: %w", plan.PackageRef, err)
			}
			buildErr := runBuild()
			if restoreErr := restore(); restoreErr != nil {
				return errors.Join(buildErr, restoreErr)
			}
			if buildErr != nil {
				return buildErr
			}
			continue
		}
		if err := runBuild(); err != nil {
			return err
		}
	}
	return nil
}

// buildCacheExists reports whether a build artifact is already cached for
// key. It is used to skip chart value injection when the package build will
// be loaded from the cache instead of run.
func (i *Installer) buildCacheExists(key string) bool {
	if key == "" || i.Config.BuildCache == "" {
		return false
	}
	_, err := os.Stat(buildCacheFilePath(i.Config.BuildCache, key))
	return err == nil
}

// buildCacheKeys memoizes cache-key input hashes for one build plan.
type buildCacheKeys struct {
	hashes map[string]string
}

func newBuildCacheKeys() *buildCacheKeys {
	return &buildCacheKeys{hashes: make(map[string]string)}
}

// key derives the cache key of a build command from its stable key and the
// hashes of its inputs, which are taken when the build runs. It is empty when
// the command declares no stable key.
func (k *buildCacheKeys) key(command distribution.BuildCommand) (string, error) {
	if command.CacheKey == "" {
		return "", nil
	}
	parts := []string{command.CacheKey}
	for _, dir := range command.CacheKeyInputs.Dirs {
		hash, err := k.dirHash(dir)
		if err != nil {
			return "", err
		}
		parts = append(parts, hash)
	}
	for _, file := range command.CacheKeyInputs.Files {
		hash, err := k.fileHash(file)
		if err != nil {
			return "", err
		}
		parts = append(parts, hash)
	}
	return distribution.CacheKeyHash(parts...), nil
}

func (k *buildCacheKeys) dirHash(dir distribution.CacheKeyDir) (string, error) {
	id := dir.Path + "\x00" + strings.Join(dir.Exclude, "\x00")
	if hash, ok := k.hashes[id]; ok {
		return hash, nil
	}
	hash, err := hashDirectoryExcluding(dir.Path, dir.Exclude...)
	if err != nil {
		return "", err
	}
	k.hashes[id] = hash
	return hash, nil
}

func (k *buildCacheKeys) fileHash(path string) (string, error) {
	if hash, ok := k.hashes[path]; ok {
		return hash, nil
	}
	hash, err := hashFile(path)
	if err != nil {
		return "", err
	}
	k.hashes[path] = hash
	return hash, nil
}

// cachedBuildCommand wraps a `sealos build` command with build cache logic:
//   - Before the build: checks for an existing cached image tarball.
//   - On cache hit: runs `sealos load -i <cache-path>` and skips the build.
//   - On cache miss: runs the build, then `sealos save <image> -o <cache-path>`.
//
// key is the cache key derived from the build plan. When it is empty, which
// means the command declares no stable key, the build context directory is
// hashed instead.
func (i *Installer) cachedBuildCommand(ctx context.Context, plan distribution.BuildPlan, buildCmd Command, key string) error {
	image, ok := extractImageFromBuildArgs(buildCmd.Args)
	if !ok || image == "" {
		image = plan.Image
	}
	if image == "" || i.Config.BuildCache == "" {
		return i.run(ctx, buildCmd)
	}

	if key == "" {
		var err error
		if key, err = hashDirectory(buildCmd.Dir); err != nil {
			i.info("Warning: could not hash build context %s: %v; falling back to direct build", buildCmd.Dir, err)
			return i.run(ctx, buildCmd)
		}
	}

	cachePath := buildCacheFilePath(i.Config.BuildCache, key)

	if _, err := os.Stat(cachePath); err == nil {
		i.info("Build cache hit for %s (%s)", plan.PackageRef, key[:12])
		return i.run(ctx, Command{Name: "sealos", Args: []string{"load", "-i", cachePath}})
	}

	if err := i.run(ctx, buildCmd); err != nil {
		if len(plan.ProjectImages) > 0 {
			return fmt.Errorf("%w\nhint: images declared in project.yaml are embedded from the local containers store; every other image the package references is still pulled from its registry, so declare it in project.yaml or bundle it in the package build", err)
		}
		return err
	}
	if i.Config.DryRun {
		return nil
	}

	if err := os.MkdirAll(i.Config.BuildCache, 0o700); err != nil {
		i.info("Warning: could not create build cache directory %s: %v", i.Config.BuildCache, err)
		return nil
	}
	i.info("Saving build artifact for %s to cache (%s)", plan.PackageRef, cachePath)
	if err := i.run(ctx, Command{Name: "sealos", Args: []string{"save", "-o", cachePath, image}}); err != nil {
		i.info("Warning: failed to save build artifact to cache: %v", err)
		return nil
	}
	return nil
}

func (i *Installer) run(ctx context.Context, command Command) error {
	line := command.RedactedString()
	i.info("Running: %s", line)
	if i.Log != nil {
		_, _ = fmt.Fprintln(i.Log, line)
	}
	if i.Config.DryRun {
		return nil
	}
	if err := i.Runner.Run(ctx, command); err != nil {
		return fmt.Errorf("command failed (%s): %w", line, err)
	}
	return nil
}

func (i *Installer) pullImage(ctx context.Context, image, policy string) error {
	if strings.TrimSpace(image) == "" {
		return errors.New("image reference is required")
	}
	args := []string{"pull", "-q", image}
	if policy != "" {
		args = []string{"pull", "--policy=" + policy, "-q", image}
	}
	return i.run(ctx, Command{Name: "sealos", Args: args})
}

func commandImage(command Command) string {
	if command.Name != "sealos" || len(command.Args) < 2 || command.Args[0] != "run" {
		return ""
	}
	for index := 1; index < len(command.Args); index++ {
		arg := strings.TrimSpace(command.Args[index])
		if arg == "" || arg == "--force" || arg == "--package" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && index+1 < len(command.Args) {
				index++
			}
			continue
		}
		return arg
	}
	return ""
}

func (i *Installer) runPackage(ctx context.Context, command Command) error {
	image := commandImage(command)
	if image == "" {
		return nil
	}
	if err := i.pullImage(ctx, image, ""); err != nil {
		return err
	}
	return i.runPulledPackage(ctx, command)
}

// runPulledPackage executes a package image that already exists locally.
func (i *Installer) runPulledPackage(ctx context.Context, command Command) error {
	image := commandImage(command)
	if image == "" {
		return nil
	}
	if err := i.capturePackageCleanupHook(ctx, image); err != nil {
		return err
	}
	if err := i.startPackage(image); err != nil {
		return err
	}
	if err := i.run(ctx, command); err != nil {
		return i.failPackage(image, err)
	}
	i.cleanupImage(ctx, image)
	return i.donePackage(image)
}

func (i *Installer) cleanupImage(ctx context.Context, image string) {
	if i.Config.DryRun || strings.TrimSpace(image) == "" {
		return
	}
	if err := i.run(ctx, Command{Name: "sealos", Args: []string{"rmi", "--force", image}}); err != nil {
		i.info("Unable to remove local package image %s: %v", image, err)
	}
}

func (i *Installer) info(format string, args ...interface{}) {
	_, _ = fmt.Fprintf(i.Stdout, "[sealos install] "+format+"\n", args...)
}

func (i *Installer) clusterStatus(ctx context.Context) (bool, bool) {
	if i.Config.DryRun {
		return false, false
	}
	output, err := i.Runner.Output(ctx, i.clusterStatusCommand())
	if err != nil {
		return false, false
	}
	return true, nodesReady(output)
}

// prepareClusterBootstrap prevents a failed distribution installation from
// reusing a local Clusterfile after the target was reset, and from resuming a
// failed initialization on a control plane that cannot be resumed. Sealos
// decides between create and install from that local file, while distribution
// install determines the real state from the target's Kubernetes files.
func (i *Installer) prepareClusterBootstrap(ctx context.Context) error {
	if i.Config.DryRun || strings.TrimSpace(i.Config.Masters) == "" {
		return nil
	}
	clusterDir := constants.ClusterDir(i.Config.ClusterName)
	if _, err := os.Stat(constants.Clusterfile(i.Config.ClusterName)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect local cluster state: %w", err)
	}

	state, err := i.remoteKubernetesState(ctx)
	if err != nil {
		return fmt.Errorf("check remote Kubernetes state before bootstrap: %w", err)
	}
	switch state {
	case "initialized":
		return i.rejectFailedClusterBootstrap()
	case "partial":
		return fmt.Errorf("remote Kubernetes state for cluster %q is incomplete; run `sealos distribution reset` before retrying", i.Config.ClusterName)
	case "absent":
		backup := fmt.Sprintf("%s.stale-%d", clusterDir, time.Now().UnixNano())
		if err := os.Rename(clusterDir, backup); err != nil {
			return fmt.Errorf("archive stale local cluster state %s: %w", clusterDir, err)
		}
		i.info("Archived stale local cluster state at %s", backup)
		return nil
	default:
		return fmt.Errorf("remote Kubernetes state check returned unexpected result %q", state)
	}
}

// rejectFailedClusterBootstrap refuses to resume a failed cluster
// initialization when the control plane files exist but the Kubernetes API is
// not reachable. kubeadm init cannot be resumed on the partial state, and the
// local ClusterFailed Clusterfile would only make sealos run reject the
// cluster with a less actionable error.
func (i *Installer) rejectFailedClusterBootstrap() error {
	cf := clusterfile.NewClusterFile(constants.Clusterfile(i.Config.ClusterName))
	if err := cf.Process(); err != nil {
		return nil
	}
	cluster := cf.GetCluster()
	if cluster == nil || (cluster.Status.Phase != v2.ClusterFailed && cluster.Status.Phase != v2.ClusterInProcess) {
		return nil
	}
	return fmt.Errorf("Kubernetes control plane files exist on the master but the Kubernetes API is not reachable and cluster %q is in phase %s; kubeadm init cannot be resumed on a partially initialized control plane. Run `sealos distribution reset` and retry", i.Config.ClusterName, cluster.Status.Phase)
}

func (i *Installer) remoteKubernetesState(ctx context.Context) (string, error) {
	script := `if [ -f /etc/kubernetes/admin.conf ] && [ -f /etc/kubernetes/manifests/kube-apiserver.yaml ]; then
  printf initialized
elif [ -e /etc/kubernetes/admin.conf ] || [ -e /etc/kubernetes/manifests/kube-apiserver.yaml ]; then
  printf partial
else
  printf absent
fi`
	args := i.withCluster([]string{"exec"})
	args = append(args, "--roles", "master", "--capture-output", script)
	output, err := i.Runner.Output(ctx, Command{Name: "sealos", Args: args})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func (i *Installer) ciliumStatus(ctx context.Context) bool {
	if i.Config.DryRun {
		return false
	}
	output, err := i.Runner.Output(ctx, i.kubectlCommand(
		"get", "daemonset", "cilium", "--namespace", "kube-system", "--output", "json",
	))
	return err == nil && daemonSetReady(output)
}

func (i *Installer) waitCiliumReady(ctx context.Context) error {
	return i.waitUntil(ctx, func() (bool, error) {
		output, err := i.Runner.Output(ctx, i.kubectlCommand(
			"get", "daemonset", "cilium", "--namespace", "kube-system", "--output", "json",
		))
		if err != nil {
			return false, nil
		}
		return daemonSetReady(output), nil
	})
}

func daemonSetReady(output []byte) bool {
	var status struct {
		Status struct {
			DesiredNumberScheduled int `json:"desiredNumberScheduled"`
			NumberReady            int `json:"numberReady"`
		} `json:"status"`
	}
	if err := json.Unmarshal(output, &status); err != nil {
		return false
	}
	return status.Status.DesiredNumberScheduled > 0 &&
		status.Status.NumberReady >= status.Status.DesiredNumberScheduled
}

func (i *Installer) waitClusterReady(ctx context.Context) error {
	deadline := time.NewTimer(i.Config.WaitTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		output, err := i.Runner.Output(ctx, i.clusterStatusCommand())
		if err == nil && nodesReady(output) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for Kubernetes nodes to become ready")
		case <-ticker.C:
		}
	}
}

func (i *Installer) waitKubernetesAPI(ctx context.Context) error {
	deadline := time.NewTimer(i.Config.WaitTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		if _, err := i.Runner.Output(ctx, i.clusterStatusCommand()); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for Kubernetes API")
		case <-ticker.C:
		}
	}
}

func (i *Installer) clusterStatusCommand() Command {
	if strings.TrimSpace(i.Config.Masters) != "" {
		args := i.withCluster([]string{"exec"})
		args = append(args, "--roles", "master", "--capture-output", "kubectl get nodes --no-headers")
		return Command{Name: "sealos", Args: args}
	}
	kubeconfig := constants.NewPathResolver(clusterName(i.Config)).AdminFile()
	return Command{Name: "kubectl", Args: []string{"--kubeconfig", kubeconfig, "get", "nodes", "--no-headers"}}
}

func (i *Installer) kubectlCommand(args ...string) Command {
	if strings.TrimSpace(i.Config.Masters) == "" {
		return Command{Name: "kubectl", Args: args}
	}
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, "kubectl")
	for _, arg := range args {
		parts = append(parts, shellQuote(arg))
	}
	execArgs := i.withCluster([]string{"exec"})
	execArgs = append(execArgs, "--roles", "master", "--capture-output", strings.Join(parts, " "))
	return Command{Name: "sealos", Args: execArgs}
}

func nodesReady(output []byte) bool {
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return false
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" || strings.Contains(line, "NotReady") {
			return false
		}
	}
	return true
}

func (i *Installer) kubernetesCommand(image string) Command {
	args := []string{"run", "--force", "--allow-existing-runtime", image}
	args = i.withCluster(args)
	appendArg := func(name, value string) {
		if value != "" {
			args = append(args, name, value)
		}
	}
	appendArg("--masters", i.Config.Masters)
	appendArg("--nodes", i.Config.Nodes)
	appendArg("--env", "KUBEADM_POD_SUBNET="+i.Config.PodCIDR)
	appendArg("--env", "KUBEADM_SERVICE_SUBNET="+i.Config.ServiceCIDR)
	appendArg("--env", "KUBEADM_MAX_PODS="+strconv.Itoa(i.Config.MaxPods))
	appendArg("--env", "KUBEADM_SERVICE_RANGE="+i.Config.ServiceNodePortRange)
	appendArg("--env", "criData="+i.Config.ContainerdStorage)
	appendArg("--env", "registryPassword="+i.Config.RegistryPass)
	appendArg("--pk", i.Config.SSHKey)
	appendArg("--pk-passwd", i.Config.SSHKeyPasswd)
	appendArg("--passwd", i.Config.SSHPassword)
	appendArg("--user", i.Config.User)
	appendArg("--port", strconv.Itoa(int(i.Config.SSHPort)))
	return Command{Name: "sealos", Args: args}
}

func (i *Installer) systemPackageCommand(image string) Command {
	return i.nodePackageWithEnvs(image, map[string]string{
		"registryDomain":   "sealos.hub",
		"registryPort":     "5000",
		"registryUsername": "admin",
		"registryPassword": i.Config.RegistryPass,
	})
}

// nodePackageWithEnvs builds a `sealos run --package` command for a package
// whose init hook provisions every node, such as the container runtime stack
// and Kubernetes itself.
func (i *Installer) nodePackageWithEnvs(image string, env map[string]string) Command {
	return i.packageCommand(image, env, true)
}

// packageImageWithEnvs builds a `sealos run --package` command for a
// cluster-scoped package. Those hooks manage cluster-level resources such as
// Helm releases and CRDs, so they are executed once on the master instead of
// concurrently on every worker.
func (i *Installer) packageImageWithEnvs(image string, env map[string]string) Command {
	return i.packageCommand(image, env, false)
}

func (i *Installer) packageCommand(image string, env map[string]string, allNodes bool) Command {
	args := []string{"run", "--package", "--force", image}
	args = i.withCluster(args)
	appendArg := func(name, value string) {
		if strings.TrimSpace(value) != "" {
			args = append(args, name, value)
		}
	}
	appendArg("--masters", i.Config.Masters)
	if allNodes {
		appendArg("--nodes", i.Config.Nodes)
	}
	appendArg("--pk", i.Config.SSHKey)
	appendArg("--pk-passwd", i.Config.SSHKeyPasswd)
	appendArg("--passwd", i.Config.SSHPassword)
	appendArg("--user", i.Config.User)
	if i.Config.SSHPort != 0 {
		appendArg("--port", strconv.Itoa(int(i.Config.SSHPort)))
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		appendArg("--env", key+"="+env[key])
	}
	return Command{Name: "sealos", Args: args}
}

// cloudOpenEBSStorage is the hostpath base directory the Sealos Cloud
// bootstrap has always passed to the openebs image.
const cloudOpenEBSStorage = "/var/openebs"

// cloudOpenEBSStoragePrefix keeps the Sealos Cloud bootstrap at its historical
// hostpath base directory when openebsStorage is not set.
func (i *Installer) cloudOpenEBSStoragePrefix() string {
	if prefix := strings.TrimSpace(i.Config.OpenEBSStorage); prefix != "" {
		return prefix
	}
	return cloudOpenEBSStorage
}

// openebsPackageEnv selects the storage mode and layout of the openebs package
// image. Without a volume group the package installs the hostpath localpv
// provisioner; with one it installs the LVM localpv driver instead. An empty
// OpenEBSStorage leaves the hostpath base directory to the package default,
// and the NFS CSI driver is only installed on request.
func openebsPackageEnv(cfg Config) map[string]string {
	env := map[string]string{"OPENEBS_NFS_CSI": strconv.FormatBool(cfg.EnableOpenebsNFSCSI)}
	if prefix := strings.TrimSpace(cfg.OpenEBSStorage); prefix != "" {
		env["OPENEBS_STORAGE_PREFIX"] = prefix
	}
	if vg := strings.TrimSpace(cfg.OpenEBSLVMVolumeGroup); vg != "" {
		env["OPENEBS_LVM_VG_NAME"] = vg
		if groups := strings.TrimSpace(cfg.OpenEBSLVMVolumeGroups); groups != "" {
			env["OPENEBS_LVM_VOLUME_GROUPS"] = groups
		}
	}
	return env
}

var (
	openEBSLVMVolumeGroupPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]*$`)
	openEBSLVMStorageClassNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	openEBSStoragePrefixPattern       = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
)

// validateOpenEBSLVM mirrors the validators of the openebs package init hook
// so invalid values fail before any node is touched.
func validateOpenEBSLVM(volumeGroup, volumeGroups string) error {
	volumeGroup = strings.TrimSpace(volumeGroup)
	if volumeGroup != "" && !openEBSLVMVolumeGroupPattern.MatchString(volumeGroup) {
		return fmt.Errorf("OpenEBS LVM volume group %q must start with a letter or digit and contain only letters, digits, '.', '_', '-', '+'", volumeGroup)
	}
	volumeGroups = strings.TrimSpace(volumeGroups)
	if volumeGroups == "" {
		return nil
	}
	if volumeGroup == "" {
		return errors.New("OpenEBS LVM volume groups require an OpenEBS LVM volume group")
	}
	seen := map[string]bool{}
	for _, entry := range strings.Split(volumeGroups, ",") {
		className, vg, found := strings.Cut(entry, ":")
		className, vg = strings.TrimSpace(className), strings.TrimSpace(vg)
		if !found || className == "" || vg == "" {
			return fmt.Errorf("OpenEBS LVM volume groups entry %q must look like <storageClassName>:<volumeGroup>", entry)
		}
		if !openEBSLVMStorageClassNamePattern.MatchString(className) {
			return fmt.Errorf("OpenEBS LVM volume groups entry %q has an invalid StorageClass name", entry)
		}
		if !openEBSLVMVolumeGroupPattern.MatchString(vg) {
			return fmt.Errorf("OpenEBS LVM volume groups entry %q has an invalid volume group name", entry)
		}
		switch className {
		case "openebs-backup", "openebs-vg-lvm":
			return fmt.Errorf("OpenEBS LVM volume groups cannot use the fixed StorageClass name %q", className)
		}
		if seen[className] {
			return fmt.Errorf("OpenEBS LVM volume groups contain duplicate StorageClass name %q", className)
		}
		seen[className] = true
	}
	return nil
}

func validateServiceNodePortRange(value string) error {
	parts := strings.Split(strings.TrimSpace(value), "-")
	if len(parts) != 2 {
		return fmt.Errorf("service NodePort range must be in the form START-END: %q", value)
	}
	start, err := strconv.Atoi(parts[0])
	if err != nil {
		return fmt.Errorf("service NodePort range has an invalid start port: %q", value)
	}
	end, err := strconv.Atoi(parts[1])
	if err != nil {
		return fmt.Errorf("service NodePort range has an invalid end port: %q", value)
	}
	if start < 1 || end > 65535 || start > end {
		return fmt.Errorf("service NodePort range must be within 1-65535 and ordered: %q", value)
	}
	return nil
}

func (i *Installer) ensureServiceNodePortRange(ctx context.Context) error {
	if i.Config.DryRun {
		return nil
	}
	if err := validateServiceNodePortRange(i.Config.ServiceNodePortRange); err != nil {
		return err
	}
	if err := i.run(ctx, i.serviceNodePortRangeCommand()); err != nil {
		return fmt.Errorf("configure Kubernetes service NodePort range: %w", err)
	}
	if err := i.waitForAPIServer(ctx); err != nil {
		return fmt.Errorf("wait for Kubernetes API Server after NodePort range change: %w", err)
	}
	return nil
}

func (i *Installer) serviceNodePortRangeCommand() Command {
	value := i.Config.ServiceNodePortRange
	script := fmt.Sprintf(`set -eu
manifest=/etc/kubernetes/manifests/kube-apiserver.yaml
node_port_range=%q
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
if [ ! -f "$manifest" ]; then
  echo "kube-apiserver manifest not found: $manifest" >&2
  exit 1
fi
annotation="sealos.io/service-node-port-range: \"${node_port_range}\""
if grep -Eq "^[[:space:]]*- --service-node-port-range=${node_port_range}$" "$manifest" && \
   grep -Fq "$annotation" "$manifest"; then
  exit 0
fi
if grep -q -- '--service-node-port-range=' "$manifest"; then
  awk -v node_port_range="$node_port_range" '
    $0 ~ /^[[:space:]]*- --service-node-port-range=/ {
      sub(/=.*/, "=" node_port_range)
    }
    { print }
  ' "$manifest" > "$tmp"
else
  awk -v node_port_range="$node_port_range" '
    { print }
    /--service-cluster-ip-range=/ {
      print "    - --service-node-port-range=" node_port_range
    }
  ' "$manifest" > "$tmp"
fi
cp "$tmp" "$manifest"
if ! grep -q '^  annotations:' "$manifest"; then
	awk '
	  { print }
	  /^metadata:/ { print "  annotations:" }
	' "$manifest" > "$tmp"
	cp "$tmp" "$manifest"
fi
if grep -q -- 'sealos.io/service-node-port-range:' "$manifest"; then
	awk -v node_port_range="$node_port_range" '
	  $0 ~ /^[[:space:]]*sealos.io\/service-node-port-range:/ {
	    sub(/:.*/, ": \"" node_port_range "\"")
	  }
	  { print }
	' "$manifest" > "$tmp"
else
	awk -v node_port_range="$node_port_range" '
	  { print }
	  /^  annotations:/ {
	    print "    sealos.io/service-node-port-range: \"" node_port_range "\""
	  }
	' "$manifest" > "$tmp"
fi
cp "$tmp" "$manifest"`, value)
	args := i.withCluster([]string{"exec"})
	args = append(args, "--roles", "master", script)
	return Command{Name: "sealos", Args: args}
}

func (i *Installer) waitForAPIServer(ctx context.Context) error {
	return i.waitUntil(ctx, func() (bool, error) {
		_, err := i.Runner.Output(ctx, i.kubectlCommand("get", "--raw=/readyz"))
		return err == nil, nil
	})
}

func (i *Installer) ciliumCommand(image string) Command {
	return i.imageWithEnvs(image, map[string]string{
		"KUBEADM_POD_SUBNET":    i.Config.PodCIDR,
		"KUBEADM_SERVICE_RANGE": i.Config.ServiceNodePortRange,
		"CILIUM_MASKSIZE":       i.Config.CiliumMaskSize,
	})
}

func (i *Installer) kubernetesPackageCommand(image string) Command {
	return i.nodePackageWithEnvs(image, map[string]string{
		"KUBEADM_POD_SUBNET":     i.Config.PodCIDR,
		"KUBEADM_SERVICE_SUBNET": i.Config.ServiceCIDR,
		"KUBEADM_SERVICE_RANGE":  i.Config.ServiceNodePortRange,
		"KUBEADM_MAX_PODS":       strconv.Itoa(i.Config.MaxPods),
		"KUBEADM_CONTAINERD_DIR": i.Config.ContainerdStorage,
		"registryDomain":         "sealos.hub",
		"registryPort":           "5000",
		"registryUsername":       "admin",
		"registryPassword":       i.Config.RegistryPass,
	})
}

func (i *Installer) ciliumPackageCommand(image string) Command {
	return i.packageImageWithEnvs(image, map[string]string{
		"KUBEADM_POD_SUBNET":    i.Config.PodCIDR,
		"KUBEADM_SERVICE_RANGE": i.Config.ServiceNodePortRange,
		"CILIUM_MASKSIZE":       i.Config.CiliumMaskSize,
	})
}

func (i *Installer) imageWithEnv(image, key, value string) Command {
	return i.imageWithEnvs(image, map[string]string{key: value})
}

func (i *Installer) imageWithEnvs(image string, env map[string]string) Command {
	args := []string{"run", "--force", image}
	args = i.withCluster(args)
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--env", key+"="+env[key])
	}
	return Command{Name: "sealos", Args: args}
}

func (i *Installer) runImage(image string) Command {
	return Command{Name: "sealos", Args: i.withCluster([]string{"run", "--force", image})}
}

func (i *Installer) withCluster(args []string) []string {
	if i == nil {
		return args
	}
	name := strings.TrimSpace(i.Config.ClusterName)
	if name == "" || name == "default" {
		return args
	}
	return append(args, "--cluster", name)
}

type cloudConfig struct {
	CloudDomain             string
	CloudPort               string
	RegionUID               string
	DatabaseGlobalCockroach string
	DatabaseLocalCockroach  string
	DatabaseMongo           string
	PasswordSalt            string
	JWTInternal             string
	JWTRegional             string
	JWTGlobal               string
	TLSRejectUnauthorized   bool
}

func (i *Installer) cloudConfig(ctx context.Context) (cloudConfig, error) {
	config := cloudConfig{
		CloudDomain:           i.Config.CloudDomain,
		CloudPort:             strconv.Itoa(int(i.Config.CloudPort)),
		TLSRejectUnauthorized: true,
	}
	if i.Config.DryRun {
		return config, nil
	}
	data, err := i.requiredResourceData(ctx, "configmap", "sealos-config", "sealos-system", []string{
		"cloudDomain",
		"cloudPort",
		"regionUID",
		"databaseGlobalCockroachdbURI",
		"databaseLocalCockroachdbURI",
		"databaseMongodbURI",
		"passwordSalt",
		"jwtInternal",
		"jwtRegional",
		"jwtGlobal",
	})
	if err != nil {
		return cloudConfig{}, fmt.Errorf("read sealos-config: %w", err)
	}
	values := map[string]*string{
		"cloudDomain":                  &config.CloudDomain,
		"cloudPort":                    &config.CloudPort,
		"regionUID":                    &config.RegionUID,
		"databaseGlobalCockroachdbURI": &config.DatabaseGlobalCockroach,
		"databaseLocalCockroachdbURI":  &config.DatabaseLocalCockroach,
		"databaseMongodbURI":           &config.DatabaseMongo,
		"passwordSalt":                 &config.PasswordSalt,
		"jwtInternal":                  &config.JWTInternal,
		"jwtRegional":                  &config.JWTRegional,
		"jwtGlobal":                    &config.JWTGlobal,
	}
	for key, target := range values {
		*target = data[key]
	}
	value, err := i.kubectlValue(ctx, "get", "configmap", "cert-config", "-n", "sealos-system", "-o", "jsonpath={.data.CERT_MODE}")
	if err == nil {
		config.TLSRejectUnauthorized = value == "self-signed"
	}
	return config, nil
}

func (i *Installer) requiredResourceData(ctx context.Context, resource, name, namespace string, required []string) (map[string]string, error) {
	timeout := 2 * time.Minute
	if i.Config.WaitTimeout > 0 && i.Config.WaitTimeout < timeout {
		timeout = i.Config.WaitTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	var lastErr error
	for {
		output, err := i.kubectlValue(ctx, "get", resource, name, "-n", namespace, "-o", "json")
		if err == nil {
			var object struct {
				Data map[string]string `json:"data"`
			}
			if decodeErr := json.Unmarshal([]byte(output), &object); decodeErr != nil {
				lastErr = fmt.Errorf("decode %s: %w", resource, decodeErr)
			} else {
				missing := make([]string, 0)
				for _, key := range required {
					if strings.TrimSpace(object.Data[key]) == "" {
						missing = append(missing, key)
					}
				}
				if len(missing) == 0 {
					return object.Data, nil
				}
				lastErr = fmt.Errorf("missing fields: %s", strings.Join(missing, ", "))
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("timed out waiting for value: %w", lastErr)
		case <-ticker.C:
		}
	}
}

func (i *Installer) objectStorageCredentials(ctx context.Context) (string, string, error) {
	type credentialSource struct {
		name      string
		accessKey string
		secretKey string
	}
	sources := []credentialSource{
		{name: "object-storage-secret", accessKey: "accesskey", secretKey: "secretkey"},
		{name: "object-storage-user-0", accessKey: "CONSOLE_ACCESS_KEY", secretKey: "CONSOLE_SECRET_KEY"},
	}

	timeout := 2 * time.Minute
	if i.Config.WaitTimeout > 0 && i.Config.WaitTimeout < timeout {
		timeout = i.Config.WaitTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	var lastErr error
	for {
		for _, source := range sources {
			data, err := i.secretData(ctx, source.name, "objectstorage-system")
			if err != nil {
				lastErr = err
				continue
			}
			accessKey, err := base64.StdEncoding.DecodeString(data[source.accessKey])
			if err != nil {
				lastErr = fmt.Errorf("decode object storage access key from %s: %w", source.name, err)
				continue
			}
			if len(accessKey) == 0 {
				lastErr = fmt.Errorf("object storage access key from %s is empty", source.name)
				continue
			}
			secretKey, err := base64.StdEncoding.DecodeString(data[source.secretKey])
			if err != nil {
				lastErr = fmt.Errorf("decode object storage secret key from %s: %w", source.name, err)
				continue
			}
			if len(secretKey) == 0 {
				lastErr = fmt.Errorf("object storage secret key from %s is empty", source.name)
				continue
			}
			return string(accessKey), string(secretKey), nil
		}

		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-deadline.C:
			if lastErr == nil {
				lastErr = errors.New("no valid object storage credential source found")
			}
			return "", "", fmt.Errorf("read object storage credentials: %w", lastErr)
		case <-ticker.C:
		}
	}
}

func (i *Installer) secretData(ctx context.Context, name, namespace string) (map[string]string, error) {
	output, err := i.kubectlValue(ctx, "get", "secret", name, "-n", namespace, "-o", "json")
	if err != nil {
		return nil, err
	}
	var object struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &object); err != nil {
		return nil, fmt.Errorf("decode secret %s: %w", name, err)
	}
	return object.Data, nil
}

func (i *Installer) kubectlValue(ctx context.Context, args ...string) (string, error) {
	output, err := i.Runner.Output(ctx, i.kubectlCommand(args...))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func (i *Installer) ensurePlatformNamespaces(ctx context.Context) error {
	if i.Config.DryRun {
		return nil
	}
	for _, namespace := range []string{"sealos", "sealos-system"} {
		if _, err := i.Runner.Output(ctx, i.kubectlCommand("get", "namespace", namespace)); err == nil {
			continue
		}
		if err := i.run(ctx, i.kubectlCommand("create", "namespace", namespace)); err != nil {
			return err
		}
	}
	return nil
}

func (i *Installer) waitForConfigMap(ctx context.Context, name, namespace string) error {
	if i.Config.DryRun {
		return nil
	}
	return i.waitUntil(ctx, func() (bool, error) {
		_, err := i.Runner.Output(ctx, i.kubectlCommand("get", "configmap", name, "-n", namespace))
		return err == nil, nil
	})
}

func (i *Installer) runCloud(ctx context.Context, images Images, config cloudConfig) error {
	return i.runCloudWithOptions(ctx, images, config, true)
}

func (i *Installer) runCloudWithOptions(ctx context.Context, images Images, config cloudConfig, includeInfrastructure bool) error {
	if err := i.runPackage(ctx, i.imageWithEnvs(images.CloudDesktopFrontend, map[string]string{
		"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "certSecretName": "wildcard-cert",
		"passwordEnabled": "true", "passwordSalt": config.PasswordSalt, "regionUID": config.RegionUID,
		"databaseMongodbURI":           config.DatabaseMongo + "/sealos-auth?authSource=admin",
		"databaseLocalCockroachdbURI":  config.DatabaseLocalCockroach,
		"databaseGlobalCockroachdbURI": config.DatabaseGlobalCockroach,
		"jwtInternal":                  config.JWTInternal, "jwtRegional": config.JWTRegional, "jwtGlobal": config.JWTGlobal,
	})); err != nil {
		return err
	}
	if err := i.waitForDesktop(ctx); err != nil {
		return err
	}

	commands := []Command{
		i.imageWithEnvs(images.CloudUserController, map[string]string{"cloudDomain": config.CloudDomain, "apiserverPort": "6443"}),
		i.imageWithEnvs(images.CloudTerminalController, map[string]string{"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "userNamespace": "user-system", "wildcardCertSecretName": "wildcard-cert", "wildcardCertSecretNamespace": "sealos-system"}),
		i.runImage(images.CloudAppController),
		i.imageWithEnvs(images.CloudAccountService, map[string]string{"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort}),
		i.runImage(images.CloudLicenseController),
		i.imageWithEnv(images.CloudJobInitController, "PASSWORD_SALT", config.PasswordSalt),
		i.runImage(images.CloudJobHeartbeatController),
	}
	if includeInfrastructure {
		commands = append(commands,
			i.imageWithEnvs(images.CloudResourcesController, map[string]string{"MONGO_URI": config.DatabaseMongo, "DEFAULT_NAMESPACE": "resources-system"}),
			i.imageWithEnvs(images.CloudAccountController, map[string]string{"MONGO_URI": config.DatabaseMongo, "TRAFFIC_MONGO_URI": config.DatabaseMongo, "cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "DEFAULT_NAMESPACE": "account-system", "GLOBAL_COCKROACH_URI": config.DatabaseGlobalCockroach, "LOCAL_COCKROACH_URI": config.DatabaseLocalCockroach, "LOCAL_REGION": config.RegionUID, "ACCOUNT_API_JWT_SECRET": config.JWTInternal}),
		)
	}
	for _, command := range commands {
		if err := i.runPackage(ctx, command); err != nil {
			return err
		}
	}
	if err := i.waitForNamespace(ctx); err != nil {
		return err
	}

	tlsEnv := map[string]string{"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "certSecretName": "wildcard-cert"}
	if config.TLSRejectUnauthorized {
		tlsEnv["tlsRejectUnauthorized"] = "0"
	}
	frontendCommands := []Command{
		i.imageWithEnvs(images.CloudApplaunchpadFrontend, tlsEnv),
		i.imageWithEnvs(images.CloudTerminalFrontend, tlsEnv),
		i.imageWithEnvs(images.CloudDBProviderFrontend, tlsEnv),
		i.imageWithEnvs(images.CloudCostCenterFrontend, map[string]string{"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "certSecretName": "wildcard-cert", "transferEnabled": "true", "rechargeEnabled": "false", "jwtInternal": config.JWTInternal}),
		i.imageWithEnvs(images.CloudTemplateFrontend, tlsEnv),
		i.imageWithEnvs(images.CloudLicenseFrontend, map[string]string{"cloudDomain": config.CloudDomain, "cloudPort": config.CloudPort, "certSecretName": "wildcard-cert", "MONGODB_URI": config.DatabaseMongo + "/sealos-license?authSource=admin", "licensePurchaseDomain": "license.sealos.io"}),
		i.runImage(images.CloudDatabaseService),
		i.runImage(images.CloudLaunchpadService),
	}
	for _, command := range frontendCommands {
		if err := i.runPackage(ctx, command); err != nil {
			return err
		}
	}
	return nil
}

func (i *Installer) waitForDesktop(ctx context.Context) error {
	if i.Config.DryRun {
		return nil
	}
	return i.waitUntil(ctx, func() (bool, error) {
		output, err := i.Runner.Output(ctx, i.kubectlCommand("get", "pods", "-n", "sealos", "--no-headers"))
		if err != nil {
			return false, err
		}
		found := false
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && (strings.Contains(fields[0], "desktop-frontend") || strings.HasPrefix(fields[0], "sealos-desktop-")) {
				found = true
				if !strings.Contains(line, "Running") {
					return false, nil
				}
			}
		}
		return found, nil
	})
}

func (i *Installer) waitForNamespace(ctx context.Context) error {
	if i.Config.DryRun {
		return nil
	}
	return i.waitUntil(ctx, func() (bool, error) {
		_, err := i.Runner.Output(ctx, i.kubectlCommand("get", "ns", "ns-admin"))
		return err == nil, nil
	})
}

func (i *Installer) waitUntil(ctx context.Context, ready func() (bool, error)) error {
	deadline := time.NewTimer(i.Config.WaitTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		ok, err := ready()
		if err == nil && ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("timed out waiting for Sealos Cloud resources")
		case <-ticker.C:
		}
	}
}
