# 内部用户凭证测试覆盖 TODO

状态：P0 和 P1 确定性测试覆盖已完成；验收后续工作仍开放。此清单根据
[`internal-user-credentials-test-coverage.md`](internal-user-credentials-test-coverage.md) 整理。

更新时间：2026-09-10。

`[ ]` 表示测试或决策仍未完成。只有在建议测试已经实现、必需断言通过，并记录了对应的定向
命令后，才可以勾选。真实外部系统证据是独立的验收门禁，不能从单元测试完成推断出来。

下面列出的 P0 单元测试、HTTP 测试和真实 Handler 集成测试已在当前 worktree 增加，并通过[验证命令](#验证)验证。
其余未勾选项目仍然开放，不能视为已完成。

## P0：正确性和安全性

### InternalUserReconciler

- [x] **IU-001** 在 `controllers/internalcredentialstest` 增加
  `TestInternalUserReconcileCreatesStableResources`。只提供 user namespace 和 base
  `ClusterRole`，验证 finalizer、stable ServiceAccount、base `ClusterRoleBinding`、ownership
  labels、关闭 ServiceAccount automount、Active/Ready 状态，以及第二次 reconcile 幂等。
- [x] **IU-002** 增加 `TestInternalUserSuspendRevokesLeasesAndRemovesBaseBinding`。验证非终态
  target lease 变为 `Revoked`，终态 lease 不变，base binding 被删除，状态变为 `Suspended` 且
  Ready=False，并触发 requeue。
- [x] **IU-003** 增加 `TestInternalUserDeletionWaitsForLeaseFinalizers`。验证删除流程等待 target lease
  finalizer；随后删除 base binding 和 stable ServiceAccount，最后移除 InternalUser finalizer。
- [x] **IU-004** 增加 `TestInternalUserRejectsInvalidIdentityAndOwnership`。覆盖非法 profile、
  issuer/subject、派生名称，以及错误 controller/user/UID labels；验证 fail-closed，不能接管或
  删除无关资源。
- [x] **IU-005** 增加 `TestInternalUserRejectsUnsafeStableAccount`。覆盖 stable ServiceAccount 的
  legacy token references，以及 base binding 异常的 `roleRef`/subject；验证已有对象不被修改。
- [x] 明确并测试失败分支无法写入 failure status 时的行为。当前 reconciler 部分分支忽略了
  `setStatus` 错误，但成功和 suspend 分支会返回该错误。
- [x] 增加 namespace/base role 缺失、lease list 失败、删除失败、finalizer 更新失败和 status 更新
  失败场景。

### CredentialLeaseReconciler

- [x] **LEASE-UNIT-001** 增加 `TestBaseLeaseUsesStableServiceAccount`。验证 base profile 准备时记录
  stable ServiceAccount 和 bound Secret，不创建临时 ServiceAccount/binding，并写入完整 status reference。
- [x] **LEASE-UNIT-002** 增加 `TestIssuedLeaseExpiresAndCleansResources`。验证过期的 `Issued` lease
  变为 `Expired`，按顺序清理资源、删除 finalizer，不生成替代资源；过期前返回有上限的 requeue。
- [x] **LEASE-UNIT-003** 增加 `TestConsumedLeaseExpiresAfterResponseLoss`。使用注入 clock，验证在
  `ConsumedAt + maxTTL` 后过期并清理，不会再次调用 token；截止时间前返回正 requeue。
- [x] **LEASE-UNIT-004** 增加 `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption`。验证
  elevated lease 的空 status 被规范化，且不准备 ServiceAccount、Secret 或 binding。
- [x] **LEASE-UNIT-005** 增加 `TestLeaseRejectsInvalidTargetAndProfile`。覆盖 target 不存在、不 active、
  identity 不匹配和 suspended，以及非法 requester/target、TTL、approval ID、approval reference；
  验证终态失败不准备资源。
- [x] **LEASE-UNIT-006** 增加 `TestLeaseRejectsExistingResourceShapeMismatch`。覆盖临时 binding 的 role/subject
  不匹配、ServiceAccount legacy token references、Secret 非空 data/StringData、Secret UID 缺失和
  stable account automount/ownership 不匹配；验证不能接管对象。
- [x] 所有 P0 lease 拒绝路径都要验证：不调用 TokenRequest、不读取 Secret data，并验证文档规定的
  Warning Event。

### Broker HTTP 和接口边界

- [x] **BROKER-HTTP-001** 在 `pkg/broker` 增加 `TestInternalApproveRejectsUnauthenticatedOrInvalidClients`。
  覆盖缺少、不受信任、过期和错误 key usage 的客户端证书，以及 nil internal CA；验证请求被拒绝且
  不创建 lease。
- [x] **BROKER-HTTP-002** 增加 `TestInternalApproveValidatesAndPersistsRequest`。覆盖 method、错误/未知字段/
  多段 JSON、非法 approval ID/reason/TTL/identity、缺少或 suspended target、Create 失败和 Status.Update
  失败；验证状态码安全、不泄露内部错误、不留下可用半成品 approval。
- [x] **BROKER-HTTP-003** 增加 `TestInternalApproveBindsApprovalIDToOriginalRequest`。验证首次返回 `201`，
  相同重试返回相同 reference，改变 target/TTL/reason 返回 `409`，并发提交只持久化一条 approval。
- [x] **BROKER-HTTP-004** 增加 `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState`。覆盖其他用户兑换、
  requester/target 不匹配、非法或过期 reference、错误 profile/namespace、非法资源引用和重放；验证不
  调用 TokenIssuer。
- [x] **BROKER-HTTP-005** 增加 `TestElevatedRedeemValidatesTokenIssuerResult`。覆盖空 token、过期或超过 TTL 的
  token、缺少 audience、issuer 错误和 status 记录失败；验证 fail-closed，且 consumed replay barrier 保留。
- [x] **BROKER-IF-001** 在 `pkg/broker` 增加 `TestKubernetesTokenIssuerValidatesTokenReview`。覆盖 TokenRequest
  错误/空响应、TokenReview 错误、未认证结果和 audience 不匹配；验证 namespace、ServiceAccount、audience
  和 bound Secret UID 传入准确。
- [x] **BROKER-IF-002** 增加 `TestLogAuditSinkWritesAtomicNonSecretEvent`。覆盖 nil writer、取消 context、short write、
  writer 错误、并发记录和 JSON 输出；验证不能序列化 token、kubeconfig 或 Secret data。
- [x] 在 `pkg/approvaladapter/client_test.go` 增加缺失的 `BrokerHTTPClient` HTTP `201 Created` 契约测试，
  同时覆盖错误/未知/超大响应、取消、传输错误和请求中不出现敏感字段。

## P1：装配、韧性和契约边界

### Controller 装配和 scanner

- [x] 覆盖 `InternalUserReconciler.SetupWithManager` 的默认值、recorder 初始化，以及
  InternalUser/ServiceAccount/ClusterRoleBinding watches。
- [x] 覆盖 `mapManagedInternalUser` 的缺 label、有效 label 和无关对象。
- [x] 覆盖 `CredentialLeaseReconciler.SetupWithManager` 的默认值、scanner 注册失败、namespace predicate、
  managed-resource predicate 和 scan channel mapping。
- [x] 覆盖 `mapManagedLease`、`mapInternalUserToLeases` 的空 label、错误对象类型、target identity 匹配、
  list 失败和 namespace 保留。
- [x] 扩展 scanner 测试，覆盖 cancellation、list failure、事件 channel 满载和零/负 interval。

### Broker 配置和 HTTP 行为

- [x] 覆盖 `NewServer`/`normalizeConfig` 的必需依赖和字段、默认值、NaN/Inf/负 rate limit、非法 source-IP
  policy 和仅允许 HTTPS 的 cluster server，并验证返回对象已应用默认值。
- [x] 覆盖 `Handler` 的 health-check bypass、凭证产生路径的 audit 失败响应抑制、最终 audit status/result
  和 source IP。
- [x] 覆盖 `authenticateHTTP` 的重复 Authorization header、Bearer 解析、非法 principal、禁止 issuer 和
  source-IP 拒绝。
- [x] 覆盖 `handleLease` 的非法 path、GET/revoke method、NotFound/API error、requester/admin 授权、幂等
  revoke 和 audit 字段。
- [x] 覆盖 `waitPrepared`、`validatePrepared`、`markConsumed`、`markIssued`、`revoke` 的 timeout、取消、
  NotFound/API error、conflict、stable/temporary reference 和并发更新。
- [x] 扩展 `SourceIPPolicy` 测试，覆盖 IPv4/IPv6、host:port 和裸地址、重复/带空格 header、nil CIDR 和
  CIDR 边界。

### 审批适配器接口

- [x] 扩展 `Notifier` 契约测试，覆盖取消、通知错误、重复通知重试，以及只包含 reference 和非敏感元数据。
  适配器边界使用内存 test double；协议相关测试归属于实际选用的具体通知实现。
- [x] 扩展 `ApprovalSource` 测试，覆盖 not-found、非 APPROVED、格式错误、超大响应和 API error；验证生产
  source 使用权威 instance 数据，而不是 callback 字段。
- [x] 扩展 `mock.Poll`/`processApproval` 测试，覆盖 source/approver/notifier 错误、取消 context、关闭/空
  channel 和 retry。
- [x] 增加 `InitiatorID != TargetSubject` fixture。要么从权威数据解析 target，要么明确记录并测试为什么
  initiator 就是 target；不能让这个契约保持隐含状态。

## P0 集成测试

- [x] 增加 `TestApprovalAdapterToBrokerServerE2E`，建议放在 `pkg/approvaladapter/mock` 或独立 adapter 集成包。
  复用 `MockServer`、`MockSource`、`BrokerHTTPClient` 和内存 `Notifier` test double，但让 client 通过 TLS
  调用真实 `broker.Server.Handler()`。
- [x] 使用由 `InternalClientCA` 签发的客户端证书，验证真实 internal mTLS 认证。
- [x] 验证外部审批查询、Broker `201`、`AwaitingRedemption` lease 持久化、幂等重试和只返回 reference 的响应。
- [x] 使用同一个 fake client 运行真实 `CredentialLeaseReconciler`，验证 `Prepared` 状态、资源 reference、
  labels、关闭 automount、Secret data 为空和 Secret UID。
- [x] 使用 static authenticated target 和 recording TokenIssuer 调用真实 elevated endpoint，验证只调用
  一次 token、状态为 `Issued`、重放被拒绝，并且不同 subject 在调用 TokenIssuer 前被拒绝。
- [x] 捕获通知并验证交付相同 reference，且不包含 token、kubeconfig 或 Secret data。

## 验收和发布检查

- [x] 增加独立 `TestEnvtestKubernetesTokenIssuerResponseLoss` acceptance-tagged 测试，使用 envtest/Kubernetes
  和真实 `KubernetesTokenIssuer`；测试 harness 不读取 Secret data 或持久化返回 token。
- [x] 每完成一批 P0，运行 controller、scanner、Broker 和 approval adapter 定向测试。
- [x] 并发和重试测试完成后，对 Broker 和 adapter package 运行 `go test -race`。
- [x] 修复现有 envtest/etcd、default namespace 和历史 fixture 问题后，重新运行 `go test ./...`。
- [x] 在测试覆盖缺口文档中补充已完成的测试名称和命令。
- [ ] 只有对应的测试集群或真实外部系统证据存在时，才更新验收文档；单元/集成测试完成不等同于现场验收证据。

## 验证

已完成的 P0 项通过以下命令验证。命令均在 `controllers/user` 目录执行：

```sh
go test ./controllers/internalcredentialstest -run '^TestInternalUser' -count=1 -v
go test ./controllers/internalcredentialstest -run '^(TestBaseLease|TestIssuedLease|TestConsumedLease|TestApprovedLease|TestLeaseRejects)' -count=1 -v
go test ./pkg/broker -run '^(TestInternalApprove|TestElevatedRedeem|TestKubernetesTokenIssuer|TestLogAuditSink)' -count=1 -v
go test ./pkg/approvaladapter -run '^TestBrokerHTTPClient' -count=1 -v
go test ./pkg/approvaladapter/mock -run '^(TestApprovalAdapterToBrokerServerE2E|TestProcessApprovalUsesAuthoritativeTarget)' -count=1 -v
```

这些命令不覆盖现场验收证据。P1 确定性测试另外通过以下命令验证：

```sh
go test ./controllers -run 'Test(InternalUserSetup|InternalUserMap|CredentialLeaseSetup|CredentialLeaseMap|CredentialLeaseScanner)' -count=1 -v
go test ./controllers/internalcredentialstest ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
go test -race ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
```

独立 acceptance-tagged envtest 测试另外通过以下命令验证：

```sh
GOTOOLCHAIN=go1.25.0 \
KUBEBUILDER_ASSETS="$(./bin/setup-envtest use -i -p path 1.32.0)" \
USE_EXISTING_CLUSTER=false \
go test -tags=acceptance ./pkg/broker -run '^TestEnvtestKubernetesTokenIssuerResponseLoss$' -count=1 -v
```

随后使用以下命令验证完整测试套件：

```sh
GOTOOLCHAIN=go1.25.0 \
KUBEBUILDER_ASSETS="$(./bin/setup-envtest use -i -p path 1.32.0)" \
USE_EXISTING_CLUSTER=false \
go test ./... -count=1
```

这些命令均通过。剩余未勾选项目仅属于现场外部系统证据，不属于本地测试套件。

## 推荐顺序

1. P1 controller 装配、scanner、配置和 HTTP 边界场景。
2. P1 Broker 状态转换、source-IP、audit 和适配器接口场景。
3. 现场验收和完整测试套件发布检查。
