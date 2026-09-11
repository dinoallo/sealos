# 内部用户凭证测试覆盖审查

状态：P0 和 P1 确定性测试覆盖已完成；剩余验收证据记录在验收状态文档中。本文件是覆盖审查记录，
不是验收报告或 TODO 清单。

最近验证：2026-09-11。

## 扫描范围

本次扫描覆盖：

- [`InternalUserReconciler`](../controllers/internal_user_controller.go)
- [`CredentialLeaseReconciler`](../controllers/credential_lease_controller.go)
- [`broker.Server`](../pkg/broker/server.go)、其 HTTP 接口，以及
  `Authenticator`、`TokenIssuer`、`AuditSink` 接口
- [`ApprovalSource`](../pkg/approvaladapter/adapter.go)、`Approver`、`Notifier`、
  `BrokerHTTPClient` 和 mock external approval system

缺口按证据类型区分：

- 单元测试：使用 fake client 确定性验证分支或 helper。
- HTTP 契约测试：验证 handler 边界的状态码、请求/响应结构、认证和敏感信息处理。
- 集成测试：进程内组合真实组件，只在外部系统边界使用 test double。
- 验收测试：依赖真实 Kubernetes、OIDC、外部审批系统或通知服务。

## 总结

P0 和 P1 确定性测试覆盖已完成，包括独立的 InternalUser 生命周期测试、直接的
CredentialLease 状态机测试、Broker HTTP 和接口边界测试、真实 Broker Handler 的适配器
集成测试，以及独立的 envtest/Kubernetes 响应丢失测试。剩余项目是现场外部审批、通知、
网关和审计证据，统一记录在验收状态文档中。

## 当前覆盖快照

当前已有的定向测试包括：

- `controllers/internalcredentialstest/controller_test.go`：一个组合的 stable/elevated
  resource 测试、awaiting-redemption 过期、ownership 校验、清理顺序/失败和终态 finalizer
  行为。它间接调用 InternalUser reconciler，但主要是 lease fixture。
- `controllers/credential_lease_scanner_test.go`：周期扫描和 missed watch event 恢复。
- `pkg/broker/server_test.go`：base 签发、audit 失败、response-loss、管理员授权、请求限制、
  internal approval 持久化、专用 mTLS、elevated redeem 和 source-IP 校验。
- `pkg/broker/oidc_test.go`：签名/claim 校验、算法拒绝和 JWKS 故障时 fail-closed。
- `pkg/approvaladapter/mock/mock_test.go`：mock 外部审批生命周期、source 查询、适配器
  pipeline 和 poll 处理。
- `pkg/approvaladapter/client_test.go`、`adapter_test.go`：HTTPS endpoint 校验、approval
  payload 过滤和 reference 校验；mock pipeline 测试通过通用 `Notifier` 接口验证通知交付。

扫描发现的测试已全部实现并验证，包括 InternalUser 生命周期/错误套件、六个 P0
CredentialLease 场景、internal approval 和 elevated redeem 的 P0 负向场景、Kubernetes
TokenIssuer 和 LogAuditSink 接口场景、HTTP `201` BrokerHTTPClient 契约、initiator/target
不同的 fixture、真实 Broker Handler E2E，以及 P1 装配、配置、HTTP、状态 helper、source-IP、
Notifier、ApprovalSource 和 mock Poll/processApproval 场景。独立 acceptance-tagged envtest
测试和本地完整测试套件也已通过。现场外部系统证据仍未完成，统一记录在
[`internal-user-credentials-acceptance-status.md`](internal-user-credentials-acceptance-status.md)。

下方表格保留扫描记录并指向已实现的测试，不是待办测试列表。

## P0 覆盖记录：正确性和安全性

### InternalUserReconciler

| ID | 测试 | 必须断言 |
| --- | --- | --- |
| IU-001 | `TestInternalUserReconcileCreatesStableResources` | 只提供 namespace 和 base `ClusterRole` 时，reconcile 创建 finalizer、stable ServiceAccount、base `ClusterRoleBinding` 和 Active/Ready 状态。ServiceAccount 必须设置 `automountServiceAccountToken=false` 和正确 ownership labels；第二次 reconcile 幂等。 |
| IU-002 | `TestInternalUserSuspendRevokesLeasesAndRemovesBaseBinding` | 非终态 lease 变为 `Revoked`，终态 lease 不变；base binding 被删除；状态变为 `Suspended`，Ready=False，并返回正的 requeue。 |
| IU-003 | `TestInternalUserDeletionWaitsForLeaseFinalizers` | 目标 lease 仍有 lease finalizer 时先 requeue；lease finalizer 消失后，先删除 base binding 和 stable ServiceAccount，再删除 InternalUser finalizer。 |
| IU-004 | `TestInternalUserRejectsInvalidIdentityAndOwnership` | role profile、issuer/subject 或派生名称非法时 fail-closed。错误 controller、user 或 UID label 的已有 ServiceAccount/binding 既不能被接管，也不能被删除。 |
| IU-005 | `TestInternalUserRejectsUnsafeStableAccount` | 含 legacy token references 的 stable ServiceAccount 被拒绝；已有 base binding 的 `roleRef` 或 subject 异常时拒绝且不修改。 |

namespace/base role 缺失、撤销 lease 时的 list 错误、删除错误、finalizer 更新错误和 status 更新错误
均已覆盖；失败状态本身更新失败时的行为也已明确并测试。

### CredentialLeaseReconciler

| ID | 测试 | 必须断言 |
| --- | --- | --- |
| LEASE-UNIT-001 | `TestBaseLeaseUsesStableServiceAccount` | 有效 base profile lease 记录目标 stable ServiceAccount 和 bound Secret，不创建临时 ServiceAccount/binding，并设置正确 phase/reference。 |
| LEASE-UNIT-002 | `TestIssuedLeaseExpiresAndCleansResources` | `ExpirationTimestamp` 已过期的 `Issued` lease 变为 `Expired`，按文档顺序清理资源，删除 finalizer，且不生成新资源。未过期时返回有上限的正 requeue。 |
| LEASE-UNIT-003 | `TestConsumedLeaseExpiresAfterResponseLoss` | 没有记录签发结果的 consumed lease 在 `ConsumedAt + maxTTL` 后过期，使用注入的 clock 清理资源，且不会再次签发 token；截止时间前 requeue。 |
| LEASE-UNIT-004 | `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption` | 能由 elevated immutable spec 识别的空 phase lease 被规范化为 `AwaitingRedemption`，且不创建 ServiceAccount、Secret 或 binding。 |
| LEASE-UNIT-005 | `TestLeaseRejectsInvalidTargetAndProfile` | target 不存在、不 active、identity 不匹配和 suspended 分别走预期路径；非法 requester/target、TTL、approval ID、approval reference 变为终态失败且不准备资源。 |
| LEASE-UNIT-006 | `TestLeaseRejectsExistingResourceShapeMismatch` | 已有临时 binding 的 `roleRef`/subject 不匹配、ServiceAccount 含 legacy token reference、Secret 含 data/StringData、Secret UID 缺失，以及 stable account automount/ownership 不匹配时 fail-closed，不能接管对象。 |

已实现的 P0 断言包括：不调用 TokenRequest、不读取 Secret data。reconciler 明确记录 Warning Event
的错误路径也验证了 Event 内容。

### Broker 接口和接口实现

| ID | 测试 | 必须断言 |
| --- | --- | --- |
| BROKER-HTTP-001 | `TestInternalApproveRejectsUnauthenticatedOrInvalidClients` | 缺少客户端证书、不受信任客户端证书、错误 key usage 和过期证书均被拒绝；internal CA 为 nil 时 endpoint 不可用；不能创建 lease。 |
| BROKER-HTTP-002 | `TestInternalApproveValidatesAndPersistsRequest` | 非法 method、错误/未知字段/多段 JSON、非法 approval ID/reason/TTL/identity、缺少 target、suspended target、client Create 失败和 Status.Update 失败都返回文档规定状态，不能泄露 Kubernetes 错误，也不能留下可用的半成品 approval。 |
| BROKER-HTTP-003 | `TestInternalApproveBindsApprovalIDToOriginalRequest` | 首次请求返回 `201`；相同重试返回同一个 reference；改变 target、TTL 或 reason 的重试返回 `409`；并发提交只产生一条持久化 approval。 |
| BROKER-HTTP-004 | `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState` | 其他用户兑换、requester/target 不匹配、过期或格式错误 reference、错误 profile、错误 namespace、缺失/非法资源引用以及已消费/已兑换状态均被拒绝，且不调用 TokenIssuer。 |
| BROKER-HTTP-005 | `TestElevatedRedeemValidatesTokenIssuerResult` | 空 token、已过期 token、超出 TTL 窗口的 token、缺少配置 audience、issuer 错误和记录 status 失败均 fail-closed。consumed marker 仍是重放屏障，不能返回凭证响应。 |
| BROKER-IF-001 | `TestKubernetesTokenIssuerValidatesTokenReview` | TokenRequest 错误/空响应、TokenReview 错误、未认证结果和 audience 不匹配均被拒绝；传入的 namespace、ServiceAccount、audience 和 bound Secret UID 必须准确。 |
| BROKER-IF-002 | `TestLogAuditSinkWritesAtomicNonSecretEvent` | nil writer、取消 context、short write、writer 错误、并发记录和 JSON 输出均有覆盖。序列化事件只能包含 `AuditEvent` 字段，不能包含 token、kubeconfig 或 Secret data。 |

internal approval 和 elevated redeem 的负向矩阵，以及 `BrokerHTTPClient` 的 `201 Created` 契约，
均已由上方测试覆盖。

## P1 覆盖记录：装配、韧性和契约边界

### InternalUser 和 CredentialLease 装配

以下定向测试现已覆盖：

- `controllers/controller_wiring_test.go`：`TestInternalUserSetupWithManagerDefaultsAndWatches`、
  `TestInternalUserMapManagedInternalUserFiltersTypesAndLabels`、
  `TestCredentialLeaseSetupWithManagerDefaultsScannerPredicatesAndMapping`、
  `TestCredentialLeaseSetupWithManagerReturnsScannerRegistrationError`、
  `TestCredentialLeaseMapInternalUserToLeasesMatchesIdentityAndPreservesNamespace` 和
  `TestCredentialLeaseScannerHandlesCancellationListFailureFullChannelAndDefaultIntervals`。

### Broker 配置和 HTTP 行为

以下 Broker 测试现已覆盖：

- `pkg/broker/server_behavior_test.go`：`TestNewServerNormalizesDefaultsAndRejectsInvalidConfiguration`、
  `TestNewServerRejectsNonFiniteAndNegativeRateLimits`、
  `TestHandlerBypassesHealthzAndAuditsRejectedRequests`、
  `TestAuthenticateHTTPValidatesBearerPrincipalIssuerAndSourceIP`、
  `TestHandleLeaseMethodsAuthorizationErrorsAndIdempotentRevoke`、
  `TestBrokerLeaseStateHelpersCoverTimeoutCancellationReferencesAndCAS`、
  `TestBrokerLeaseStateHelpersHandleAPIErrorsAndConcurrentCAS` 和
  `TestSourceIPPolicySupportsIPv4IPv6AddressFormsNilCIDRsAndBoundaries`。

- `NewServer`/`normalizeConfig`：每个必需依赖和字段、默认值、NaN/Inf/负 rate limit、非法
  source-IP policy 和仅允许 HTTPS 的 cluster server，并验证返回的 server 已应用默认值。
- `Handler`：health check 绕过 authentication/audit/rate limiting；所有产生凭证的路径在 audit
  失败时都不提交缓存响应；audit event 含最终 status/result 和 source IP。
- `authenticateHTTP`：重复 Authorization header、大小写不敏感的 Bearer scheme、格式错误 bearer、
  非法 principal、禁止 issuer 和 source-IP 拒绝。
- `handleLease`：非法 path、GET/revoke method 矩阵、NotFound/API error、requester 与 admin 授权、
  幂等 revoke 和 audit 字段。
- `waitPrepared`、`validatePrepared`、`markConsumed`、`markIssued`、`revoke`：timeout、取消、
  NotFound/API error、conflict、stable/temporary reference 结构和并发更新。
- `SourceIPPolicy`：IPv4/IPv6、host:port 和裸 remote address、重复或带空格的 trusted header、
  nil CIDR，以及允许 CIDR 边界。

### 审批适配器接口

以下 adapter 测试现已覆盖：

- `pkg/approvaladapter/client_test.go` 的 `BrokerHTTPClient`：
  `TestBrokerHTTPClientAcceptsCreatedResponse`、`TestBrokerHTTPClientRejectsInvalidResponses`、
  `TestBrokerHTTPClientPropagatesCancellationAndTransportErrors` 和
  `TestBrokerHTTPClientSubmitsOnlyApprovalRecord` 覆盖 HTTP `201`、错误/未知/超大响应、取消、传输
  错误、endpoint 校验，以及序列化请求不包含 token/kubeconfig 字段。
- `pkg/approvaladapter/adapter_test.go` 的 `Notifier`：
  `TestNotifierContractSupportsCancellationDeliveryErrorsRetriesAndReferenceOnlyMetadata`。
- `pkg/approvaladapter/mock/approval_processing_test.go` 的 `ApprovalSource`：
  `TestMockSourceRejectsNotFoundMalformedOversizedAndAPIError`；权威 target fixture 仍为
  `TestProcessApprovalUsesAuthoritativeTarget`。
- `pkg/approvaladapter/mock/approval_processing_test.go` 的 `mock.Poll`、`processApproval`：
  `TestMockProcessApprovalPropagatesSourceApproverNotifierErrorsAndCancellation`、
  `TestMockPollHandlesClosedEmptyChannelsAndRetriesRepeatedApprovalCodes` 和
  `TestMockPollCancellationStopsAnInFlightApproval`。

适配器边界使用内存 Notifier test double；协议相关的投递测试归属于实际选用的具体通知实现。

## P1 验证

以下命令均在 `controllers/user` 目录执行并通过：

```sh
go test ./controllers -run 'Test(InternalUserSetup|InternalUserMap|CredentialLeaseSetup|CredentialLeaseMap|CredentialLeaseScanner)' -count=1 -v
go test ./controllers/internalcredentialstest ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
go test -race ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
```

这些命令均通过。带 acceptance tag 的 envtest 检查和完整
`go test ./...` 测试套件记录在验收状态文档中。现场外部系统证据仍是独立的验收门禁。

## 集成和验收覆盖

`TestApprovalAdapterToBrokerServerE2E` 已按以下方式实现：

```text
MockServer（外部审批 API）
        |
        v
MockSource -> mock.Poll/processApproval -> BrokerHTTPClient
                                             |
                                             v
                                  真实 broker.Server.Handler()
                                             |
                                             v
                                  fake client + lease reconciler
                                             |
                                    Notifier (test double)
```

该测试会创建并批准 mock 外部审批，读取权威 instance，通过真实 `BrokerHTTPClient` 和 Broker
handler 的 mTLS 提交，验证持久化的 `AwaitingRedemption` lease，运行真实 lease reconciler，
完成一次 redeem，并检查重放和不同 subject 的拒绝；同时确认 Notifier 只收到 reference 和
非敏感 metadata。

独立的 `TestEnvtestKubernetesTokenIssuerResponseLoss` 使用 envtest/Kubernetes 和真实
`KubernetesTokenIssuer`，在测试进程内丢弃 token 响应，且不读取 Secret data。

## 验证和限制

P0 和 P1 确定性测试覆盖已完成。上方记录了定向命令；验收状态文档记录 envtest 命令和完整
`go test ./...` 发布门禁命令。使用本地 Go 1.25 工具链执行 coverage 仍不可用，coverage runtime
报告 `internal/coverage/cfile` 找不到 `testmain` package。
