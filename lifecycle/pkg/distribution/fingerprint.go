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

package distribution

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

func fingerprint(value interface{}) string {
	data, _ := json.Marshal(value)
	digest := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(digest[:])
}

// Fingerprint returns the stable identity of a package manifest. The
// description is presentation metadata and is excluded so inline and
// repository-backed manifests produce the same identity.
func (p Package) Fingerprint() string {
	identity := p
	identity.Description = ""
	return fingerprint(identity)
}

// Fingerprint returns the stable identity of a distribution manifest. The
// local package repository path and description are excluded because they are
// installation and presentation details, not part of the distribution
// identity.
func (m Manifest) Fingerprint() string {
	identity := m
	identity.PackageRepo = ""
	identity.Description = ""
	return fingerprint(identity)
}
