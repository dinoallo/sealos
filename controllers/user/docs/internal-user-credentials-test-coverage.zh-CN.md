# 内部用户凭证测试覆盖缺口

状态：P0 和 P1 确定性测试覆盖已补充；验收后续工作仍开放。本文件不是验收报告。

最近扫描：2026-09-10。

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

优先补充以下内容：

1. 增加独立的 `InternalUserReconciler` 测试套件。当前组合 fixture 预先创建了 base
   `ClusterRoleBinding`，因此没有证明 Controller 能创建或安全修复稳定 base 资源。
2. 为 `CredentialLeaseReconciler` 增加稳定 lease 路径、Issued 过期路径和
   consumed response-loss 路径的直接测试。
3. 将适配器测试中的 mock Broker handler 换成真实的 `broker.Server.Handler()`，增加一条
   HTTP 集成测试；复用 mock external approval system 和内存 `Notifier` test double。
4. 增加 identity 绑定、reference 重放、Prepared 资源校验、TokenRequest 结果校验、状态
   更新失败和 internal mTLS 认证的负向测试。
5. 增加发起人和目标不同的 fixture。当前 mock pipeline 把 `ApprovalInstance.InitiatorID`
   映射为 Broker target，而已有 fixture 两者相同，隐藏了这个风险。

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

扫描之后，当前 worktree 已增加并验证 InternalUser 生命周期/错误套件、六个 P0
CredentialLease 场景、internal approval 和 elevated redeem 的 P0 负向场景，以及
Kubernetes TokenIssuer 和 LogAuditSink 接口场景。完成状态和执行命令统一记录在
[`internal-user-credentials-test-coverage-todo.md`](internal-user-credentials-test-coverage-todo.md)。
此外还增加了 HTTP `201` BrokerHTTPClient 契约、initiator/target 不同的 fixture、真实
Broker Handler E2E，以及 P1 装配、配置、HTTP、状态 helper、source-IP、Notifier、ApprovalSource
和 mock Poll/processApproval 场景。现场验收证据仍然开放。

这些覆盖提供了良好基础，但仍缺少重要状态转换和跨组件契约。广义的验收结果不能替代下面的
确定性测试。

## P0：正确性和安全性

### InternalUserReconciler

| ID | 建议测试 | 必须断言 |
| --- | --- | --- |
| IU-001 | `TestInternalUserReconcileCreatesStableResources` | 只提供 namespace 和 base `ClusterRole` 时，reconcile 创建 finalizer、stable ServiceAccount、base `ClusterRoleBinding` 和 Active/Ready 状态。ServiceAccount 必须设置 `automountServiceAccountToken=false` 和正确 ownership labels；第二次 reconcile 幂等。 |
| IU-002 | `TestInternalUserSuspendRevokesLeasesAndRemovesBaseBinding` | 非终态 lease 变为 `Revoked`，终态 lease 不变；base binding 被删除；状态变为 `Suspended`，Ready=False，并返回正的 requeue。 |
| IU-003 | `TestInternalUserDeletionWaitsForLeaseFinalizers` | 目标 lease 仍有 lease finalizer 时先 requeue；lease finalizer 消失后，先删除 base binding 和 stable ServiceAccount，再删除 InternalUser finalizer。 |
| IU-004 | `TestInternalUserRejectsInvalidIdentityAndOwnership` | role profile、issuer/subject 或派生名称非法时 fail-closed。错误 controller、user 或 UID label 的已有 ServiceAccount/binding 既不能被接管，也不能被删除。 |
| IU-005 | `TestInternalUserRejectsUnsafeStableAccount` | 含 legacy token references 的 stable ServiceAccount 被拒绝；已有 base binding 的 `roleRef` 或 subject 异常时拒绝且不修改。 |

还应覆盖 namespace/base role 缺失、撤销 lease 时的 list 错误、删除错误、finalizer 更新错误和
status 更新错误。需要明确“失败状态本身更新失败”时的预期行为：当前部分错误分支忽略了
`setStatus` 返回的错误，而成功和 suspend 分支会返回该错误。

### CredentialLeaseReconciler

| ID | 建议测试 | 必须断言 |
| --- | --- | --- |
| LEASE-UNIT-001 | `TestBaseLeaseUsesStableServiceAccount` | 有效 base profile lease 记录目标 stable ServiceAccount 和 bound Secret，不创建临时 ServiceAccount/binding，并设置正确 phase/reference。 |
| LEASE-UNIT-002 | `TestIssuedLeaseExpiresAndCleansResources` | `ExpirationTimestamp` 已过期的 `Issued` lease 变为 `Expired`，按文档顺序清理资源，删除 finalizer，且不生成新资源。未过期时返回有上限的正 requeue。 |
| LEASE-UNIT-003 | `TestConsumedLeaseExpiresAfterResponseLoss` | 没有记录签发结果的 consumed lease 在 `ConsumedAt + maxTTL` 后过期，使用注入的 clock 清理资源，且不会再次签发 token；截止时间前 requeue。 |
| LEASE-UNIT-004 | `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption` | 能由 elevated immutable spec 识别的空 phase lease 被规范化为 `AwaitingRedemption`，且不创建 ServiceAccount、Secret 或 binding。 |
| LEASE-UNIT-005 | `TestLeaseRejectsInvalidTargetAndProfile` | target 不存在、不 active、identity 不匹配和 suspended 分别走预期路径；非法 requester/target、TTL、approval ID、approval reference 变为终态失败且不准备资源。 |
| LEASE-UNIT-006 | `TestLeaseRejectsExistingResourceShapeMismatch` | 已有临时 binding 的 `roleRef`/subject 不匹配、ServiceAccount 含 legacy token reference、Secret 含 data/StringData、Secret UID 缺失，以及 stable account automount/ownership 不匹配时 fail-closed，不能接管对象。 |

P0 断言必须包括：不调用 TokenRequest、不读取 Secret data。reconciler 明确记录 Warning Event 的错误
路径还应验证 Event 内容。

### Broker 接口和接口实现

| ID | 建议测试 | 必须断言 |
| --- | --- | --- |
| BROKER-HTTP-001 | `TestInternalApproveRejectsUnauthenticatedOrInvalidClients` | 缺少客户端证书、不受信任客户端证书、错误 key usage 和过期证书均被拒绝；internal CA 为 nil 时 endpoint 不可用；不能创建 lease。 |
| BROKER-HTTP-002 | `TestInternalApproveValidatesAndPersistsRequest` | 非法 method、错误/未知字段/多段 JSON、非法 approval ID/reason/TTL/identity、缺少 target、suspended target、client Create 失败和 Status.Update 失败都返回文档规定状态，不能泄露 Kubernetes 错误，也不能留下可用的半成品 approval。 |
| BROKER-HTTP-003 | `TestInternalApproveBindsApprovalIDToOriginalRequest` | 首次请求返回 `201`；相同重试返回同一个 reference；改变 target、TTL 或 reason 的重试返回 `409`；并发提交只产生一条持久化 approval。 |
| BROKER-HTTP-004 | `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState` | 其他用户兑换、requester/target 不匹配、过期或格式错误 reference、错误 profile、错误 namespace、缺失/非法资源引用以及已消费/已兑换状态均被拒绝，且不调用 TokenIssuer。 |
| BROKER-HTTP-005 | `TestElevatedRedeemValidatesTokenIssuerResult` | 空 token、已过期 token、超出 TTL 窗口的 token、缺少配置 audience、issuer 错误和记录 status 失败均 fail-closed。consumed marker 仍是重放屏障，不能返回凭证响应。 |
| BROKER-IF-001 | `TestKubernetesTokenIssuerValidatesTokenReview` | TokenRequest 错误/空响应、TokenReview 错误、未认证结果和 audience 不匹配均被拒绝；传入的 namespace、ServiceAccount、audience 和 bound Secret UID 必须准确。 |
| BROKER-IF-002 | `TestLogAuditSinkWritesAtomicNonSecretEvent` | nil writer、取消 context、short write、writer 错误、并发记录和 JSON 输出均有覆盖。序列化事件只能包含 `AuditEvent` 字段，不能包含 token、kubeconfig 或 Secret data。 |

已有 Broker 测试覆盖了主要正向路径，但 internal approval 和 elevated redeem 是安全边界，仍需
上面的负向矩阵。`BrokerHTTPClient` 还需要 HTTP `201 Created` 测试，因为真实首次 approval 返回
`201`，当前 client 测试主要覆盖 `200`。

## P1：装配、韧性和契约边界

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

这些命令不包含 envtest/Kubernetes、现场外部系统证据或完整 `go test ./...` 发布检查；这些仍是独立
验收门禁。

## 推荐端到端测试

现有 `TestIntegrationFullPipeline` 很有价值，但其中的 Broker 是自定义 `httptest` handler。建议增加
第二条测试，组合如下：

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

建议名称：`TestApprovalAdapterToBrokerServerE2E`。

测试应当：

1. 在 `MockServer` 创建 pending approval、审批通过，再通过 `MockSource` 读取权威 instance。
2. 使用真实 `BrokerHTTPClient` 通过 TLS 调用真实 Broker handler。使用由 `InternalClientCA` 签发的
   测试客户端证书，使 internal approval endpoint 真正经过 mTLS 校验。
3. 断言 Broker 返回 `201`，持久化 `AwaitingRedemption` lease，并且响应只包含一次性 reference
   和非敏感元数据。
4. 使用同一个 fake client 运行真实 `CredentialLeaseReconciler`，断言 lease 变为 `Prepared`，稳定/临时
   资源结构正确，ownership labels 正确，ServiceAccount automount 关闭，Secret data 为空并记录 UID。
5. 用 static authenticated target 和 recording `TokenIssuer` 调用真实 elevated redeem endpoint，断言
   只调用一次 token，状态为 `Issued`，重放不会再次调用或返回凭证。
6. 捕获 `Notifier` 输入，断言包含相同 reference，不包含 token、kubeconfig 或 Secret data。
7. 换成不同 subject 再兑换，断言在调用 TokenIssuer 前被拒绝。

第二条带 acceptance tag 的测试可以进一步替换 fake client 和 recording issuer，使用 envtest/Kubernetes
API 及真实 `KubernetesTokenIssuer`。测试 harness 不应读取 Secret data，也不应持久化返回的 token。

## 建议执行顺序

1. 增加 InternalUser 生命周期套件，以及两个缺失的 lease 状态机套件（Issued 过期和 consumed
   response loss）。
2. 增加 Broker 负向/状态/mTLS 测试和 `201 Created` client 契约测试。
3. 增加 mapping、scanner、配置、audit、TokenIssuer 和 notifier 边界测试。
4. 增加使用真实 Broker handler 的 `TestApprovalAdapterToBrokerServerE2E`。
5. 将真实外部审批/通知服务和完整集群证据作为独立验收测试；不要让它们成为确定性单元测试的前置条件。

## 验证基线和限制

本次扫描基线已通过当前 worktree 中可用的 controller、scanner、Broker 和 approval adapter 定向测试。
现有 envtest/etcd、default namespace 和历史 fixture 问题修复后，仍应重新运行完整测试套件。使用本地
Go 1.25 工具链执行 coverage 时失败，coverage runtime 报告 `internal/coverage/cfile` 找不到
`testmain` package。

实现建议测试后，应在本文件记录测试名称、执行命令，并明确区分仍需现场验收的证据。
