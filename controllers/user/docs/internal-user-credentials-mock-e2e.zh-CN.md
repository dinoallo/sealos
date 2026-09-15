# Internal User 凭据 Mock 端到端测试流程

状态：测试环境和验收环境运行手册。

归档日期：2026-09-15。

本文使用 `controllers/user/test/mock` 下的 mock 组件，对 `InternalUser` 和
`CredentialLease` 执行端到端测试。流程分为快速本地 acceptance 测试和手工
Kubernetes 集群测试两部分。

英文主文档见
[internal-user-credentials-mock-e2e.md](internal-user-credentials-mock-e2e.md)。

## 1. 范围与当前限制

Mock 组件包括：

| 组件 | 替代对象 | 用途 |
| --- | --- | --- |
| `test-oidc-provider` | 外部 OIDC issuer | Authorization Code + PKCE、JWKS、可配置用户和 claims |
| `mock-approval-server` | 外部审批 API | 创建、查询、通过和拒绝审批记录 |
| `mailhog` | SMTP relay | 通过 Web UI 捕获通知邮件 |
| `internal-user-cli` 调试 Pod | 本地 CLI 工作机 | 在集群内部执行用户 CLI、管理员 CLI 和 `curl` |

当前实现有两个细节会影响测试过程：

1. 仓库中的 `test-oidc-provider` Deployment 默认只监听 HTTP，而 Broker 和
   `internal-user-cli` 强制要求 HTTPS。下文的集群流程会为 provider 增加 TLS，
   并显式配置 Broker 和 CLI 信任该证书。
2. `cmd/internal-user-approval-adapter` 仍是集成骨架，默认不会选择
   `mock.NewMockSource` 和 `approvaladapter.EmailNotifier`。因此集群流程使用
   受支持的管理员手工审批路径：先由 `mock-approval-server` 创建权威审批记录，
   再通过 `internal-user-admin approve` 提交给 Broker。下文的本地 acceptance
   测试会覆盖完整的 source -> adapter -> Broker -> Controller -> redeem 链路。

Mock OIDC client 必须使用不带固定端口的 redirect URI，例如
`http://127.0.0.1/callback`，因为 CLI 会监听一个随机 loopback 端口。

## 2. 本地 acceptance 流程

这是在不需要 Kubernetes 集群的情况下，最快验证完整进程内行为的方法。

```sh
export REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT/controllers/user"

# OIDC discovery、PKCE、authorization code 消耗和 token mint。
go test ./test/mock/oidc-provider/... \
  -run 'Test(DiscoveryAndJWKS|AuthorizationCodePKCE|AuthorizationCodeConsumesCodeOnPKCEFailure|MintToken)$' \
  -count=1 -v

# mock 外部审批 -> adapter -> Broker -> CredentialLease -> redeem。
go test ./pkg/approvaladapter/mock \
  -run '^TestApprovalAdapterToBrokerServerE2E$' \
  -count=1 -v

# CLI reference redeem -> Broker -> Controller -> TokenIssuer。
go test -tags acceptance ./cmd/internal-user-cli \
  -run '^TestElevatedRedeemPreOIDC$' \
  -count=1 -v

# acceptance notification sink 和高权限 CLI package。
go test -tags acceptance \
  ./cmd/internal-user-cli \
  ./pkg/approvaladapter/acceptance \
  -count=1 -v

# InternalUser 和 CredentialLease 生命周期测试。
go test ./controllers/internalcredentialstest -count=1 -v
```

Acceptance mTLS 证书必须同时覆盖 TLS listener 使用的真实墙钟时间，以及测试
使用的模拟 Broker 时钟。只覆盖固定模拟时间的短期证书可能在首次编写时通过，
之后过期失败；应使用同时覆盖两者的有效期。

完整的 `go test ./controllers/...` 还需要 envtest assets：

```sh
KUBEBUILDER_ASSETS="$(setup-envtest use 1.32.0 -p path)" go test ./controllers/...
```

没有这些 assets 时，envtest 会因为缺少 `etcd` 或 `kube-apiserver` 二进制而失败。

## 3. 集群拓扑与前置条件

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
    +--> 稳定 ServiceAccount
    +--> base ClusterRoleBinding
    +--> 临时 ServiceAccount / binding / 空 bound Secret
```

前置条件：

- 一个具有 cluster-admin 权限的测试 Kubernetes 集群。
- `kubectl`、Docker、OpenSSL、Python 3 和兼容的 Go toolchain。
- cert-manager 或等价证书签发机制。
- 所有节点都能访问的镜像仓库，或其他镜像加载机制。
- 允许修改运行 CLI 的工作机上的 `/etc/hosts`。
- 不得使用生产凭据或生产审批记录。

预期断言：

| 阶段 | 必须结果 |
| --- | --- |
| 创建 `InternalUser` | Phase 为 `Active`；稳定 ServiceAccount 和 base binding 存在 |
| Base lease | `Pending -> Prepared -> Issued`；kubeconfig 可读取 Pods |
| Base 授权 | 不能创建 `InternalUser` 或 `CredentialLease` |
| Elevated approval | Lease 为 `AwaitingRedemption`，并包含 approval reference |
| Elevated redemption | Lease 为 `Issued`；返回 elevated kubeconfig |
| Elevated 资源 | 临时 ServiceAccount、binding 和空 Secret 属于该 lease |
| Elevated 授权 | 可创建 Events；不能创建 Deployment 或修改 RBAC |
| 重放 | 首次消费后，同一个 reference 被拒绝 |
| 清理 | 终态 lease 资源被删除；稳定资源保留到用户删除 |

## 4. 构建和部署

设置镜像仓库前缀：

```sh
export REGISTRY=registry.example.internal/test
```

构建控制面二进制：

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

构建控制面镜像：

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

构建 mock 镜像：

```sh
# mock 构建上下文是 controllers/user。
docker build \
  -f test/mock/oidc-provider/Dockerfile \
  -t "$REGISTRY/sealos-test-oidc-provider:latest" .

docker build \
  -f test/mock/approval-server/Dockerfile \
  -t "$REGISTRY/sealos-mock-approval-server:latest" .
```

CLI Dockerfile 要求以 `controllers` 目录作为构建上下文：

```sh
cd "$REPO_ROOT/controllers"
docker build \
  -f user/test/mock/cli/Dockerfile \
  -t "$REGISTRY/sealos-internal-user-cli:latest" .
```

推送所有镜像：

```sh
docker push "$REGISTRY/sealos-internal-user-controller:latest"
docker push "$REGISTRY/sealos-internal-credential-broker:latest"
docker push "$REGISTRY/sealos-internal-user-admission:latest"
docker push "$REGISTRY/sealos-test-oidc-provider:latest"
docker push "$REGISTRY/sealos-mock-approval-server:latest"
docker push "$REGISTRY/sealos-internal-user-cli:latest"
```

部署 CRD 和组件：

```sh
cd "$REPO_ROOT/controllers/user"

kubectl apply -f config/crd/bases/user.sealos.io_internalusers.yaml
kubectl apply -f config/crd/bases/user.sealos.io_credentialleases.yaml

kubectl apply -k config/internal-user-controller
kubectl apply -k config/broker
kubectl apply -k config/internal-user-admission
kubectl apply -k test/mock
```

将默认镜像替换为上文构建的镜像：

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

等待所有 Deployment：

```sh
kubectl -n internal-user-controller rollout status deploy/internal-user-controller
kubectl -n internal-user-controller rollout status deploy/internal-user-admission
kubectl -n internal-credential-broker rollout status deploy/internal-credential-broker
kubectl -n internal-credential-mock rollout status deploy/test-oidc-provider
kubectl -n internal-credential-mock rollout status deploy/mock-approval-server
kubectl -n internal-credential-mock rollout status deploy/mailhog
kubectl -n internal-credential-mock rollout status deploy/internal-user-cli
```

## 5. 为 OIDC mock 增加 TLS

设置测试变量：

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

创建服务端证书：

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

挂载证书并启用 TLS：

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

通过 Service 暴露 HTTPS 端口：

```sh
kubectl -n "$MOCK_NS" patch svc test-oidc-provider \
  --type=merge \
  -p '{"spec":{"ports":[{"name":"https","port":8443,"targetPort":8080}]}}'
```

替换 OIDC client redirect URI。URI 不能包含固定端口：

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

## 6. 配置 Controller 和 Broker

配置 Controller issuer allowlist：

```sh
kubectl -n "$CTRL_NS" patch cm internal-user-controller-config \
  --type=merge \
  -p "{\"data\":{\"oidc-issuers\":\"${OIDC_ISSUER}\"}}"

kubectl -n "$CTRL_NS" rollout restart deploy/internal-user-controller
kubectl -n "$CTRL_NS" rollout status deploy/internal-user-controller
```

配置 Broker：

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

将 OIDC 服务端证书复制进 Broker 信任的 ConfigMap：

```sh
TMP_CA="$(mktemp)"
kubectl -n "$MOCK_NS" get secret test-oidc-provider-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > "$TMP_CA"

kubectl -n "$BROKER_NS" create configmap test-oidc-ca \
  --from-file=ca.crt="$TMP_CA" \
  --dry-run=client -o yaml | kubectl apply -f -

rm -f "$TMP_CA"
```

挂载 CA 并设置 TLS server name：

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

增加一个用于本地测试的稳定 Service 端口：

```sh
kubectl -n "$BROKER_NS" patch svc internal-credential-broker \
  --type=merge \
  -p '{"spec":{"ports":[{"name":"https-e2e","port":9443,"targetPort":"https"}]}}'
```

## 7. 准备本地 CLI 访问并创建 InternalUser

将集群内部 hostname 映射到工作机 loopback：

```sh
sudo tee -a /etc/hosts >/dev/null <<EOF
127.0.0.1 ${OIDC_HOST}
127.0.0.1 ${BROKER_HOST}
EOF
```

在两个独立终端中启动长期运行的 port-forward：

```sh
# Terminal A
kubectl -n "$MOCK_NS" port-forward svc/test-oidc-provider 8443:8443

# Terminal B
kubectl -n "$BROKER_NS" port-forward svc/internal-credential-broker 9443:9443
```

导出服务端证书：

```sh
kubectl -n "$MOCK_NS" get secret test-oidc-provider-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > /tmp/oidc-ca.crt

kubectl -n "$BROKER_NS" get secret internal-credential-broker-tls \
  -o jsonpath='{.data.tls\.crt}' | base64 -d > /tmp/broker-ca.crt
```

构建管理员 CLI 并计算确定性资源名：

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

创建身份：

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

验证稳定资源：

```sh
kubectl get internaluser "$IU_NAME" -o yaml
kubectl -n "$USER_NS" get sa "$IU_NAME" -o yaml
kubectl get clusterrolebinding \
  -l "user.sealos.io/internal-user=${IU_NAME}" \
  -o yaml
```

预期：

```text
InternalUser.status.phase = Active
ServiceAccount.automountServiceAccountToken = false
ClusterRoleBinding.roleRef.name = internal-user-base-readonly-v1
```

## 8. 执行 base 凭据流程

构建并运行用户 CLI：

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

在浏览器中打开打印出的 authorization URL，或使用 curl：

```sh
curl -kL "<printed-authorization-url>"
```

预期输出包含 lease ID、profile、username 和 expiration。记录 lease ID：

```sh
export BASE_LEASE=<lease-id-from-output>
```

检查 lease：

```sh
kubectl -n "$BROKER_NS" get credentiallease "$BASE_LEASE" -o yaml
```

预期：

```text
spec.profile = base-readonly.v1
status.phase = Issued
status.serviceAccountRef.name = iu-...
status.boundSecretRef.name = internal-lease-secret-...
status.bindingRef = null
```

验证 RBAC：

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

## 9. 执行 elevated 凭据流程

### 9.1 创建并通过外部审批

使用 CLI 调试 Pod 中的 `curl`：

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

### 9.2 启用 Broker 内部 mTLS endpoint

生成测试 CA 和客户端证书：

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

创建 Broker client CA Secret 并启用 endpoint：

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

### 9.3 将审批记录提交给 Broker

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

记录输出：

```sh
export APPROVAL_REFERENCE=<approval-reference-from-output>
export ELEVATED_LEASE="$(kubectl -n "$BROKER_NS" get credentialleases \
  -o jsonpath='{range .items[*]}{.spec.approvalID}{" "}{.metadata.name}{"\n"}{end}' |
  awk -v id="$INSTANCE_CODE" '$1 == id {print $2}')"
```

验证等待状态：

```sh
kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o yaml
```

兑换前预期：

```text
spec.profile = cluster-ops-write.v1
status.phase = AwaitingRedemption
status.approvalExpirationTimestamp != nil
status.serviceAccountRef = null
status.boundSecretRef = null
status.bindingRef = null
```

### 9.4 兑换 elevated reference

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

预期 lease 状态：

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

验证临时资源：

```sh
SA="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.serviceAccountRef.name}')"
SECRET="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.boundSecretRef.name}')"
BINDING="$(kubectl -n "$BROKER_NS" get credentiallease "$ELEVATED_LEASE" -o jsonpath='{.status.bindingRef.name}')"

kubectl -n "$USER_NS" get sa "$SA" -o yaml
kubectl -n "$USER_NS" get secret "$SECRET" -o yaml
kubectl get clusterrolebinding "$BINDING" -o yaml
```

必须满足：

```text
ServiceAccount.automountServiceAccountToken = false
Secret.data 为空
Secret.stringData 为空
ClusterRoleBinding.roleRef.name = internal-user-cluster-ops-write-v1
```

验证 elevated RBAC：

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

### 9.5 验证重放保护

使用不同的输出路径再次执行相同兑换：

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

预期：`Broker returned HTTP 409`。不能出现第二次 TokenRequest，也不能产生
第二份 kubeconfig。

## 10. 收集证据并清理

删除资源前收集证据：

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

删除 lease 和身份：

```sh
kubectl -n "$BROKER_NS" delete credentiallease \
  "$BASE_LEASE" "$ELEVATED_LEASE" \
  --ignore-not-found

kubectl delete internaluser "$IU_NAME" --ignore-not-found
```

不要绕过 finalizer。必须允许 Controller 在 `InternalUser` 删除完成前清理临时资源。

删除 mock Deployment：

```sh
kubectl -n "$MOCK_NS" delete -k "$REPO_ROOT/controllers/user/test/mock"
```

## 11. 完整 adapter 和 MailHog 路径

`mock-approval-server` 只保存外部审批状态，它本身不会向 Broker 提交审批。
`mailhog` 只有在部署的 adapter 显式使用 `approvaladapter.EmailNotifier` 时才会
收到邮件。

当前集成骨架默认不会接入 `mock.NewMockSource` 或 `EmailNotifier`。要在集群中测试
自动外部审批路径，需要增加一个只用于测试的 adapter entry point，接入：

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

该 entry point 还需要一个事件入口或轮询机制，将外部 `instanceCode` 传入 pipeline。
完成接入后，通过以下命令检查 MailHog：

```sh
kubectl -n internal-credential-mock port-forward svc/mailhog 8025:8025
```

打开 `http://localhost:8025`，验证邮件包含 approval reference，但不包含 token、
kubeconfig、private key 或 Secret data。

在完成上述接线前，集群验收使用第 9 节的管理员手工审批路径，完整 adapter pipeline
使用第 2 节的本地 acceptance 测试。

## 12. 相关文档

- [系统概览](internal-user-credentials-overview.zh-CN.md)
- [实现架构](internal-user-credentials-architecture.zh-CN.md)
- [用户 CLI](internal-user-credentials-cli.zh-CN.md)
- [管理员 CLI](internal-user-admin-cli.zh-CN.md)
- [审批适配器](internal-user-approval-adapter.zh-CN.md)
- [E2E TODO 矩阵](internal-user-credentials-e2e-todo.zh-CN.md)
- [Mock 组件说明](../test/mock/README.md)
