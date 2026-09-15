# Internal User Credentials Mock E2E Test Process

Status: runbook for test and acceptance environments.

Tracked: 2026-09-15.

This document describes an end-to-end test process for `InternalUser` and
`CredentialLease` using the mock components under
`controllers/user/test/mock`. It covers a fast local acceptance run and a
manual Kubernetes cluster run.

The Chinese companion is
[internal-user-credentials-mock-e2e.zh-CN.md](internal-user-credentials-mock-e2e.zh-CN.md).

## 1. Scope and current limitations

The mock components are:

| Component | Replaces | Purpose |
| --- | --- | --- |
| `test-oidc-provider` | External OIDC issuer | Authorization Code + PKCE, JWKS, configurable users and claims |
| `mock-approval-server` | External approval API | Create, inspect, approve, and reject approval records |
| `mailhog` | SMTP relay | Capture notification email through its Web UI |
| `internal-user-cli` debug pod | Local CLI workstation | Run the user and administrator CLIs and `curl` from inside the cluster |

Two current implementation details affect the procedure:

1. The checked-in `test-oidc-provider` Deployment listens for HTTP. The Broker
   and `internal-user-cli` require HTTPS. The cluster run below adds TLS to the
   provider and explicitly configures the Broker and CLI to trust it.
2. `cmd/internal-user-approval-adapter` is still an integration skeleton. It
   does not select `mock.NewMockSource` and `approvaladapter.EmailNotifier` by
   default. Therefore the cluster procedure uses the supported administrator
   manual approval path after `mock-approval-server` creates the authoritative
   approval record. The local acceptance tests below exercise the complete
   source -> adapter -> Broker -> Controller -> redemption path.

The mock OIDC client must use a redirect URI without a fixed port, such as
`http://127.0.0.1/callback`, because the CLI listens on a random loopback port.

## 2. Local acceptance path

This is the fastest way to validate the complete in-process behavior without a
Kubernetes cluster.

```sh
export REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT/controllers/user"

# OIDC discovery, PKCE, code consumption, and token minting.
go test ./test/mock/oidc-provider/... \
  -run 'Test(DiscoveryAndJWKS|AuthorizationCodePKCE|AuthorizationCodeConsumesCodeOnPKCEFailure|MintToken)$' \
  -count=1 -v

# Mock external approval -> adapter -> Broker -> CredentialLease -> redeem.
go test ./pkg/approvaladapter/mock \
  -run '^TestApprovalAdapterToBrokerServerE2E$' \
  -count=1 -v

# CLI reference redemption -> Broker -> Controller -> TokenIssuer.
go test -tags acceptance ./cmd/internal-user-cli \
  -run '^TestElevatedRedeemPreOIDC$' \
  -count=1 -v

# Acceptance notification sink and elevated CLI package.
go test -tags acceptance \
  ./cmd/internal-user-cli \
  ./pkg/approvaladapter/acceptance \
  -count=1 -v

# InternalUser and CredentialLease lifecycle tests.
go test ./controllers/internalcredentialstest -count=1 -v
```

The acceptance mTLS certificates must be valid for both the wall clock used by
the TLS listener and the simulated Broker clock used by the test. A short
fixed-time certificate can pass when written and fail later; use a validity
window that covers both.

The complete `go test ./controllers/...` suite additionally requires envtest
assets:

```sh
KUBEBUILDER_ASSETS="$(setup-envtest use 1.32.0 -p path)" go test ./controllers/...
```

Without those assets, envtest fails with a missing `etcd` or
`kube-apiserver` binary.

## 3. Cluster topology and prerequisites

```text
internal-user-cli
    |
    | OIDC Authorization Code + PKCE
    v
test-oidc-provider
    |
    | OIDC access token
    v
internal-credential-broker
    |
    | create/update
    v
CredentialLease
    |
    | watch / reconcile
    v
internal-user-controller
    |
    +--> stable ServiceAccount
    +--> base ClusterRoleBinding
    +--> temporary ServiceAccount / binding / empty bound Secret
```

Prerequisites:

- A test Kubernetes cluster with cluster-admin access.
- `kubectl`, Docker, OpenSSL, Python 3, and a compatible Go toolchain.
- cert-manager or an equivalent certificate provisioning mechanism.
- A container registry reachable by every node, or another image loading
  mechanism.
- Permission to modify `/etc/hosts` on the workstation running the CLI.
- No production credentials or production approval records.

Expected assertions:

| Stage | Required result |
| --- | --- |
| `InternalUser` creation | Phase is `Active`; stable ServiceAccount and base binding exist |
| Base lease | `Pending -> Prepared -> Issued`; kubeconfig can read Pods |
| Base authorization | Cannot create `InternalUser` or `CredentialLease` |
| Elevated approval | Lease is `AwaitingRedemption` and has an approval reference |
| Elevated redemption | Lease is `Issued`; elevated kubeconfig is returned |
| Elevated resources | Temporary ServiceAccount, binding, and empty Secret belong to the lease |
| Elevated authorization | Can create Events; cannot create Deployment or modify RBAC |
| Replay | The same reference is rejected after first consumption |
| Cleanup | Terminal lease resources are removed; stable resources remain until user deletion |

## 4. Build and deploy

Set the image registry prefix:

```sh
export REGISTRY=registry.example.internal/test
```

Build the control-plane binaries:

```sh
export REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT/controllers/user"

make \
  build-internal-user-controller \
  build-broker \
  build-internal-user-admission \
  build-internal-user-cli \
  build-internal-user-admin \
  TARGETARCH=amd64
```

Build the control-plane images:

```sh
docker build --build-arg TARGETARCH=amd64 \
  -f Dockerfile.internal-user-controller \
  -t "$REGISTRY/sealos-internal-user-controller:latest" .

docker build --build-arg TARGETARCH=amd64 \
  -f Dockerfile.broker \
  -t "$REGISTRY/sealos-internal-credential-broker:latest" .

docker build --build-arg TARGETARCH=amd64 \
  -f Dockerfile.internal-user-admission \
  -t "$REGISTRY/sealos-internal-user-admission:latest" .
```

Build the mock images:

```sh
# The mock build context is controllers/user.
docker build \
  -f test/mock/oidc-provider/Dockerfile \
  -t "$REGISTRY/sealos-test-oidc-provider:latest" .

docker build \
  -f test/mock/approval-server/Dockerfile \
  -t "$REGISTRY/sealos-mock-approval-server:latest" .
```

The CLI Dockerfile expects the `controllers` directory as its build context:

```sh
cd "$REPO_ROOT/controllers"
docker build \
  -f user/test/mock/cli/Dockerfile \
  -t "$REGISTRY/sealos-internal-user-cli:latest" .
```

Push all images to the registry:

```sh
docker push "$REGISTRY/sealos-internal-user-controller:latest"
docker push "$REGISTRY/sealos-internal-credential-broker:latest"
docker push "$REGISTRY/sealos-internal-user-admission:latest"
docker push "$REGISTRY/sealos-test-oidc-provider:latest"
docker push "$REGISTRY/sealos-mock-approval-server:latest"
docker push "$REGISTRY/sealos-internal-user-cli:latest"
```

Deploy the CRDs and components:

```sh
cd "$REPO_ROOT/controllers/user"

kubectl apply -f config/crd/bases/user.sealos.io_internalusers.yaml
kubectl apply -f config/crd/bases/user.sealos.io_credentialleases.yaml

kubectl apply -k config/internal-user-controller
kubectl apply -k config/broker
kubectl apply -k config/internal-user-admission
kubectl apply -k test/mock
```

Replace the default images with the images built above:

```sh
kubectl -n internal-user-controller set image deploy/internal-user-controller \
  controller="$REGISTRY/sealos-internal-user-controller:latest"

kubectl -n internal-user-controller set image deploy/internal-user-admission \
  admission="$REGISTRY/sealos-internal-user-admission:latest"

kubectl -n internal-credential-broker set image deploy/internal-credential-broker \
  broker="$REGISTRY/sealos-internal-credential-broker:latest"

kubectl -n internal-credential-mock set image deploy/test-oidc-provider \
  test-oidc-provider="$REGISTRY/sealos-test-oidc-provider:latest"

kubectl -n internal-credential-mock set image deploy/mock-approval-server \
  mock-approval-server="$REGISTRY/sealos-mock-approval-server:latest"

kubectl -n internal-credential-mock set image deploy/internal-user-cli \
  cli="$REGISTRY/sealos-internal-user-cli:latest"
```

Wait for all Deployments:

```sh
kubectl -n internal-user-controller rollout status deploy/internal-user-controller
kubectl -n internal-user-controller rollout status deploy/internal-user-admission
kubectl -n internal-credential-broker rollout status deploy/internal-credential-broker
kubectl -n internal-credential-mock rollout status deploy/test-oidc-provider
kubectl -n internal-credential-mock rollout status deploy/mock-approval-server
kubectl -n internal-credential-mock rollout status deploy/mailhog
kubectl -n internal-credential-mock rollout status deploy/internal-user-cli
```

## 5. Add TLS to the OIDC mock

Set the test variables:

```sh
export MOCK_NS=internal-credential-mock
export BROKER_NS=internal-credential-broker
export CTRL_NS=internal-user-controller
export USER_NS=internal-user-system

export OIDC_HOST=test-oidc-provider.internal-credential-mock.svc
export OIDC_ISSUER="https://${OIDC_HOST}:8443"
export OIDC_AUDIENCE=test-oidc-audience
export OIDC_CLIENT_ID=test-oidc-client

export BROKER_HOST=internal-credential-broker.internal-credential-broker.svc
export BROKER_URL="https://${BROKER_HOST}:9443"

export TEST_SUBJECT=test-user-001
export API_SERVER="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
```

Create a serving certificate:

```sh
kubectl -n "$MOCK_NS" apply -f - <<'YAML'
apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  name: test-oidc-selfsigned
  namespace: internal-credential-mock
spec:
  selfSigned: {}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: test-oidc-provider-tls
  namespace: internal-credential-mock
spec:
  secretName: test-oidc-provider-tls
  dnsNames:
  - test-oidc-provider.internal-credential-mock.svc
  - test-oidc-provider.internal-credential-mock.svc.cluster.local
  issuerRef:
    name: test-oidc-selfsigned
    kind: Issuer
YAML
```

Mount the certificate and enable TLS in the provider:

```sh
kubectl -n "$MOCK_NS" patch deploy test-oidc-provider \
  --type=strategic \
  -p '{
    "spec": {
      "template": {
        "spec": {
          "containers": [
            {
              "name": "test-oidc-provider",
              "args": [
                "-listen-address", ":8080",
                "-tls-cert-file=/tls/tls.crt",
                "-tls-key-file=/tls/tls.key"
              ],
              "livenessProbe": {
                "httpGet": {"path": "/healthz", "port": "http", "scheme": "HTTPS"}
              },
              "readinessProbe": {
                "httpGet": {"path": "/healthz", "port": "http", "scheme": "HTTPS"}
              },
              "volumeMounts": [
                {"name": "tls", "mountPath": "/tls", "readOnly": true}
              ]
            }
          ],
          "volumes": [
            {"name": "tls", "secret": {"secretName": "test-oidc-provider-tls"}}
          ]
        }
      }
    }
  }'
```

Expose the HTTPS port through the Service:

```sh
kubectl -n "$MOCK_NS" patch svc test-oidc-provider \
  --type=merge \
  -p '{"spec":{"ports":[{"name":"https","port":8443,"targetPort":8080}]}}'
```

Replace the OIDC client redirect URI. The URI must not contain a fixed port:

```sh
kubectl -n "$MOCK_NS" set env deploy/test-oidc-provider \
  SEALOS_TEST_OIDC_CONFIG='{
    "issuer":"https://test-oidc-provider.internal-credential-mock.svc:8443",
    "users":[
      {
        "sub":"test-user-001",
        "email":"test-user-001@example.internal",
        "name":"Test User One"
      }
    ],
    "clients":[
      {
        "client_id":"test-oidc-client",
        "redirect_uris":["http://127.0.0.1/callback"]
      }
    ],
    "token_audience":"test-oidc-audience",
    "token_ttl_seconds":1800
  }'

kubectl -n "$MOCK_NS" rollout restart deploy/test-oidc-provider
kubectl -n "$MOCK_NS" rollout status deploy/test-oidc-provider
```

## 6. Configure the Controller and Broker

Configure the Controller issuer allowlist:

```sh
kubectl -n "$CTRL_NS" patch cm internal-user-controller-config \
  --type=merge \
  -p "{\"data\":{\"oidc-issuers\":\"${OIDC_ISSUER}\"}}"

kubectl -n "$CTRL_NS" rollout restart deploy/internal-user-controller
kubectl -n "$CTRL_NS" rollout status deploy/internal-user-controller
```

Configure the Broker:

```sh
kubectl -n "$BROKER_NS" patch cm internal-credential-broker-config \
  --type=merge \
  -p "{
    \"data\": {
      \"oidc-issuer\": \"${OIDC_ISSUER}\",
      \"oidc-audience\": \"${OIDC_AUDIENCE}\",
      \"oidc-jwks-url\": \"\",
      \"cluster-server\": \"${API_SERVER}\"
    }
  }"
```

Copy the OIDC serving certificate into a ConfigMap trusted by the Broker:

```sh
TMP_CA="$(mktemp)"
kubectl -n "$MOCK_NS" get secret test-oidc-provider-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > "$TMP_CA"

kubectl -n "$BROKER_NS" create configmap test-oidc-ca \
  --from-file=ca.crt="$TMP_CA" \
  --dry-run=client -o yaml | kubectl apply -f -

rm -f "$TMP_CA"
```

Mount the CA and set the TLS server name:

```sh
kubectl -n "$BROKER_NS" patch deploy internal-credential-broker \
  --type=strategic \
  -p '{
    "spec": {
      "template": {
        "spec": {
          "containers": [
            {
              "name": "broker",
              "env": [
                {"name": "BROKER_OIDC_CA_FILE", "value": "/etc/broker/oidc-ca/ca.crt"},
                {"name": "BROKER_OIDC_SERVER_NAME", "value": "test-oidc-provider.internal-credential-mock.svc"}
              ],
              "volumeMounts": [
                {"name": "oidc-ca", "mountPath": "/etc/broker/oidc-ca", "readOnly": true}
              ]
            }
          ],
          "volumes": [
            {"name": "oidc-ca", "configMap": {"name": "test-oidc-ca"}}
          ]
        }
      }
    }
  }'

kubectl -n "$BROKER_NS" rollout restart deploy/internal-credential-broker
kubectl -n "$BROKER_NS" rollout status deploy/internal-credential-broker
```

Add a stable Service port for local testing:

```sh
kubectl -n "$BROKER_NS" patch svc internal-credential-broker \
  --type=merge \
  -p '{"spec":{"ports":[{"name":"https-e2e","port":9443,"targetPort":"https"}]}}'
```

## 7. Prepare local CLI access and create an InternalUser

Map the in-cluster hostnames to the workstation loopback interface:

```sh
sudo tee -a /etc/hosts >/dev/null <<EOF
127.0.0.1 ${OIDC_HOST}
127.0.0.1 ${BROKER_HOST}
EOF
```

Start two long-running port forwards in separate terminals:

```sh
# Terminal A
kubectl -n "$MOCK_NS" port-forward svc/test-oidc-provider 8443:8443

# Terminal B
kubectl -n "$BROKER_NS" port-forward svc/internal-credential-broker 9443:9443
```

Export the serving certificates:

```sh
kubectl -n "$MOCK_NS" get secret test-oidc-provider-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > /tmp/oidc-ca.crt

kubectl -n "$BROKER_NS" get secret internal-credential-broker-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > /tmp/broker-ca.crt
```

Build the administrator CLI and derive the deterministic resource name:

```sh
cd "$REPO_ROOT/controllers/user"
make build-internal-user-admin TARGETARCH=amd64 GOOS="$(go env GOOS)"

export IU_NAME="$(python3 - <<PY
import hashlib
issuer = "${OIDC_ISSUER}"
subject = "${TEST_SUBJECT}"
print("iu-" + hashlib.sha256((issuer + "\0" + subject).encode()).hexdigest()[:24])
PY
)"
```

Create the identity:

```sh
./bin/internal-user-admin-amd64 create \
  --kubeconfig "$KUBECONFIG" \
  --issuer "$OIDC_ISSUER" \
  --subject "$TEST_SUBJECT"

kubectl wait \
  --for=jsonpath='{.status.phase}'=Active \
  "internaluser/${IU_NAME}" \
  --timeout=120s
```

Verify the stable resources:

```sh
kubectl get internaluser "$IU_NAME" -o yaml
kubectl -n "$USER_NS" get sa "$IU_NAME" -o yaml
kubectl get clusterrolebinding \
  -l "user.sealos.io/internal-user=${IU_NAME}" \
  -o yaml
```

Expected:

```text
InternalUser.status.phase = Active
ServiceAccount.automountServiceAccountToken = false
ClusterRoleBinding.roleRef.name = internal-user-base-readonly-v1
```

## 8. Run the base credential workflow

Build and run the user CLI:

```sh
make build-internal-user-cli TARGETARCH=amd64 GOOS="$(go env GOOS)"

./bin/internal-user-cli-amd64 \
  --broker-url "$BROKER_URL" \
  --broker-ca-file /tmp/broker-ca.crt \
  --broker-server-name "$BROKER_HOST" \
  --oidc-issuer "$OIDC_ISSUER" \
  --oidc-ca-file /tmp/oidc-ca.crt \
  --oidc-server-name "$OIDC_HOST" \
  --client-id "$OIDC_CLIENT_ID" \
  --login-hint "$TEST_SUBJECT" \
  --requested-ttl-seconds 600 \
  --output /tmp/base.kubeconfig \
  --no-browser
```

Open the printed authorization URL in a browser, or follow it with curl:

```sh
curl -kL "<printed-authorization-url>"
```

Expected output includes the lease ID, profile, username, and expiration.
Record the lease ID:

```sh
export BASE_LEASE=<lease-id-from-output>
```

Inspect the lease:

```sh
kubectl -n "$BROKER_NS" get credentiallease "$BASE_LEASE" -o yaml
```

Expected:

```text
spec.profile = base-readonly.v1
status.phase = Issued
status.serviceAccountRef.name = iu-...
status.boundSecretRef.name = internal-lease-secret-...
status.bindingRef = null
```

Verify RBAC:

```sh
kubectl --kubeconfig /tmp/base.kubeconfig auth can-i get pods -n default
# yes

kubectl --kubeconfig /tmp/base.kubeconfig auth can-i create internalusers.user.sealos.io
# no

kubectl --kubeconfig /tmp/base.kubeconfig auth can-i \
  create credentialleases.user.sealos.io \
  -n internal-credential-broker
# no
```

## 9. Run the elevated credential workflow

### 9.1 Create and approve an external approval

Use the CLI debug pod's `curl`:

```sh
INSTANCE_CODE="$(kubectl -n "$MOCK_NS" exec deploy/internal-user-cli -- sh -c '
curl -sS -X POST http://mock-approval-server:8080/v1/approvals \
  -H "Content-Type: application/json" \
  -d "{
    \"approvalCode\":\"cluster-ops-write.v1\",
    \"initiatorID\":\"operator\",
    \"initiatorEmail\":\"operator@example.internal\",
    \"targetSubject\":\"test-user-001\",
    \"reason\":\"E2E elevated access\",
    \"requestedTTLSeconds\":600,
    \"form\":{
      \"subject\":\"test-user-001\",
      \"ttl\":\"600\",
      \"reason\":\"E2E elevated access\"
    }
  }"' | sed -E 's/.*"instanceCode":"([^"]+)".*/\1/')"

echo "$INSTANCE_CODE"

kubectl -n "$MOCK_NS" exec deploy/internal-user-cli -- \
  curl -sS -X POST \
  "http://mock-approval-server:8080/v1/approvals/${INSTANCE_CODE}/approve"

kubectl -n "$MOCK_NS" exec deploy/internal-user-cli -- \
  curl -sS \
  "http://mock-approval-server:8080/v1/approvals/${INSTANCE_CODE}"
```

### 9.2 Enable the Broker internal mTLS endpoint

Generate a test CA and client certificate:

```sh
mkdir -p /tmp/e2e-pki
cd /tmp/e2e-pki

openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
  -keyout ca.key -out ca.crt \
  -subj "/CN=internal-user-e2e-approval-ca"

openssl req -newkey rsa:2048 -nodes \
  -keyout client.key -out client.csr \
  -subj "/CN=internal-user-e2e-approval-adapter"

openssl x509 -req -in client.csr \
  -CA ca.crt -CAkey ca.key -CAcreateserial \
  -out client.crt -days 3650 \
  -extfile <(printf "extendedKeyUsage=clientAuth\n")
```

Create the Broker client CA Secret and enable the endpoint:

```sh
kubectl -n "$BROKER_NS" create secret generic \
  internal-credential-broker-client-ca \
  --from-file=ca.crt=/tmp/e2e-pki/ca.crt \
  --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "$BROKER_NS" patch cm internal-credential-broker-config \
  --type=merge \
  -p '{"data":{"internal-client-ca-file":"/etc/broker/internal-client-ca/ca.crt"}}'

kubectl -n "$BROKER_NS" rollout restart deploy/internal-credential-broker
kubectl -n "$BROKER_NS" rollout status deploy/internal-credential-broker
```

### 9.3 Submit the approved record to the Broker

```sh
cd "$REPO_ROOT/controllers/user"

./bin/internal-user-admin-amd64 approve \
  --kubeconfig "$KUBECONFIG" \
  --issuer "$OIDC_ISSUER" \
  --subject "$TEST_SUBJECT" \
  --broker-url "$BROKER_URL" \
  --broker-ca-file /tmp/broker-ca.crt \
  --broker-server-name "$BROKER_HOST" \
  --client-cert-file /tmp/e2e-pki/client.crt \
  --client-key-file /tmp/e2e-pki/client.key \
  --approval-id "$INSTANCE_CODE" \
  --approval-reason "E2E elevated access" \
  --requested-ttl-seconds 600
```

Record the output:

```sh
export APPROVAL_REFERENCE=<approval-reference-from-output>
export ELEVATED_LEASE="$(kubectl -n "$BROKER_NS" get credentialleases \
  -o jsonpath='{range .items[*]}{.spec.approvalID}{" "}{.metadata.name}{"\n"}{end}' |
  awk -v id="$INSTANCE_CODE" '$1 == id {print $2}')"
```

Verify the waiting state:

```sh
kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o yaml
```

Expected before redemption:

```text
spec.profile = cluster-ops-write.v1
status.phase = AwaitingRedemption
status.approvalExpirationTimestamp != nil
status.serviceAccountRef = null
status.boundSecretRef = null
status.bindingRef = null
```

### 9.4 Redeem the elevated reference

```sh
./bin/internal-user-cli-amd64 elevated redeem \
  --broker-url "$BROKER_URL" \
  --broker-ca-file /tmp/broker-ca.crt \
  --broker-server-name "$BROKER_HOST" \
  --oidc-issuer "$OIDC_ISSUER" \
  --oidc-ca-file /tmp/oidc-ca.crt \
  --oidc-server-name "$OIDC_HOST" \
  --client-id "$OIDC_CLIENT_ID" \
  --login-hint "$TEST_SUBJECT" \
  --approval-reference "$APPROVAL_REFERENCE" \
  --output /tmp/elevated.kubeconfig \
  --no-browser
```

Expected lease state:

```text
spec.profile = cluster-ops-write.v1
spec.target = spec.requester = test identity
status.phase = Issued
status.serviceAccountRef.name = internal-lease-...
status.bindingRef.name = internal-lease-binding-...
status.boundSecretRef.name = internal-lease-secret-...
status.consumedAt != nil
status.expirationTimestamp != nil
```

Verify the temporary resources:

```sh
SA="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.serviceAccountRef.name}')"
SECRET="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.boundSecretRef.name}')"
BINDING="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.bindingRef.name}')"

kubectl -n "$USER_NS" get sa "$SA" -o yaml
kubectl -n "$USER_NS" get secret "$SECRET" -o yaml
kubectl get clusterrolebinding "$BINDING" -o yaml
```

Required properties:

```text
ServiceAccount.automountServiceAccountToken = false
Secret.data is empty
Secret.stringData is empty
ClusterRoleBinding.roleRef.name = internal-user-cluster-ops-write-v1
```

Verify elevated RBAC:

```sh
kubectl --kubeconfig /tmp/elevated.kubeconfig auth can-i get pods -n default
# yes

kubectl --kubeconfig /tmp/elevated.kubeconfig auth can-i create events -n default
# yes

kubectl --kubeconfig /tmp/elevated.kubeconfig auth can-i create deployments.apps -n default
# no

kubectl --kubeconfig /tmp/elevated.kubeconfig auth can-i \
  create serviceaccounts \
  -n internal-user-system
# no
```

### 9.5 Verify replay protection

Run the same redemption again with a different output path:

```sh
./bin/internal-user-cli-amd64 elevated redeem \
  --broker-url "$BROKER_URL" \
  --broker-ca-file /tmp/broker-ca.crt \
  --broker-server-name "$BROKER_HOST" \
  --oidc-issuer "$OIDC_ISSUER" \
  --oidc-ca-file /tmp/oidc-ca.crt \
  --oidc-server-name "$OIDC_HOST" \
  --client-id "$OIDC_CLIENT_ID" \
  --login-hint "$TEST_SUBJECT" \
  --approval-reference "$APPROVAL_REFERENCE" \
  --output /tmp/elevated-replay.kubeconfig \
  --no-browser
```

Expected: `Broker returned HTTP 409`. There must be no second TokenRequest and
no second kubeconfig.

## 10. Collect evidence and clean up

Collect evidence before deleting resources:

```sh
mkdir -p /tmp/internal-user-e2e-evidence

kubectl get internaluser "$IU_NAME" -o yaml \
  > /tmp/internal-user-e2e-evidence/internaluser.yaml

kubectl -n "$BROKER_NS" get credentiallease "$BASE_LEASE" -o yaml \
  > /tmp/internal-user-e2e-evidence/base-lease.yaml

kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o yaml \
  > /tmp/internal-user-e2e-evidence/elevated-lease.yaml

kubectl -n "$CTRL_NS" logs deploy/internal-user-controller \
  > /tmp/internal-user-e2e-evidence/controller.log

kubectl -n "$BROKER_NS" logs deploy/internal-credential-broker \
  > /tmp/internal-user-e2e-evidence/broker.log
```

Delete the leases and identity:

```sh
kubectl -n "$BROKER_NS" delete credentiallease \
  "$BASE_LEASE" "$ELEVATED_LEASE" \
  --ignore-not-found

kubectl delete internaluser "$IU_NAME" --ignore-not-found
```

Do not bypass finalizers. The Controller must be allowed to clean temporary
resources before `InternalUser` deletion completes.

Remove the mock Deployment:

```sh
kubectl -n "$MOCK_NS" delete -k "$REPO_ROOT/controllers/user/test/mock"
```

## 11. Full adapter and MailHog path

`mock-approval-server` only stores external approval state. It does not submit
an approval to the Broker by itself. `mailhog` only receives mail when the
deployed adapter explicitly uses `approvaladapter.EmailNotifier`.

The current integration skeleton does not wire `mock.NewMockSource` or
`EmailNotifier` by default. To test the automatic external-approval path in a
cluster, add a test-only adapter entry point that wires:

```go
source := mock.NewMockSource(
    "http://mock-approval-server.internal-credential-mock.svc:8080",
)

notifier := &approvaladapter.EmailNotifier{
    SMTPHost: "mailhog.internal-credential-mock.svc",
    SMTPPort: 1025,
    From:     "internal-credential-broker@example.internal",
}

pipeline, err := approvaladapter.NewPipeline(source, brokerHTTPClient, notifier)
```

The entry point also needs an event trigger or polling mechanism that passes
the external `instanceCode` into the pipeline. After that is available, inspect
MailHog with:

```sh
kubectl -n internal-credential-mock port-forward svc/mailhog 8025:8025
```

Open `http://localhost:8025` and verify that the message contains the approval
reference but no token, kubeconfig, private key, or Secret data.

Until that wiring exists, use the administrator manual approval path in
section 9 for cluster acceptance, and use the local acceptance tests in
section 2 for the complete adapter pipeline.

## 12. Related documents

- [Overview](internal-user-credentials-overview.md)
- [Architecture](internal-user-credentials-architecture.md)
- [User CLI](internal-user-credentials-cli.md)
- [Administrator CLI](internal-user-admin-cli.md)
- [Approval adapter](internal-user-approval-adapter.md)
- [E2E TODO matrix](internal-user-credentials-e2e-todo.md)
- [Mock components README](../test/mock/README.md)
