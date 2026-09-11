# Internal User Credentials Test Coverage TODO

Status: P0 and P1 deterministic coverage complete; acceptance follow-ups remain open. This checklist is derived from
[`internal-user-credentials-test-coverage.md`](internal-user-credentials-test-coverage.md).

Last updated: 2026-09-10.

`[ ]` means the test or decision is still outstanding. Mark an item complete
only after the named test exists, its required assertions pass, and the
relevant focused command has been recorded. Live external-system evidence is a
separate acceptance gate and must not be inferred from unit-test completion.

The P0 unit, HTTP, and real-handler integration coverage listed below was added in this worktree and
verified with the commands recorded in [Verification](#verification). The
remaining unchecked items are intentionally still open.

## P0: Correctness And Security

### InternalUserReconciler

- [x] **IU-001** Add `TestInternalUserReconcileCreatesStableResources` in
  `controllers/internalcredentialstest`. Start with only the user namespace
  and base `ClusterRole`; verify finalizer, stable ServiceAccount, base
  `ClusterRoleBinding`, ownership labels, disabled ServiceAccount automount,
  Active/Ready status, and idempotence on a second reconcile.
- [x] **IU-002** Add
  `TestInternalUserSuspendRevokesLeasesAndRemovesBaseBinding`. Verify that
  non-terminal target leases become `Revoked`, terminal leases are unchanged,
  the base binding is deleted, status becomes `Suspended` with Ready=False, and
  reconciliation requeues.
- [x] **IU-003** Add `TestInternalUserDeletionWaitsForLeaseFinalizers`. Verify
  that deletion waits for target lease finalizers, then deletes the base binding
  and stable ServiceAccount before removing the InternalUser finalizer.
- [x] **IU-004** Add `TestInternalUserRejectsInvalidIdentityAndOwnership`.
  Cover invalid profile, issuer/subject, and derived name, plus wrong
  controller/user/UID labels. Verify fail-closed behavior and no adoption or
  deletion of unrelated resources.
- [x] **IU-005** Add `TestInternalUserRejectsUnsafeStableAccount`. Cover legacy
  token references on the stable ServiceAccount and unexpected base binding
  `roleRef` or subject. Verify that existing objects are not mutated.
- [x] Decide and test the behavior when a failure branch cannot write its
  failure status. The current reconciler ignores some `setStatus` errors but
  returns them in success and suspend branches.
- [x] Add error cases for missing namespace/base role, lease-list failure,
  delete failure, finalizer update failure, and status update failure.

### CredentialLeaseReconciler

- [x] **LEASE-UNIT-001** Add `TestBaseLeaseUsesStableServiceAccount`.
  Verify base-profile preparation records the stable ServiceAccount and bound
  Secret, creates no temporary ServiceAccount or binding, and writes complete
  status references.
- [x] **LEASE-UNIT-002** Add `TestIssuedLeaseExpiresAndCleansResources`.
  Verify expired `Issued` leases become `Expired`, clean resources in order,
  remove the finalizer, and do not create replacements. Verify bounded requeue
  before expiration.
- [x] **LEASE-UNIT-003** Add `TestConsumedLeaseExpiresAfterResponseLoss`.
  Use an injected clock to verify expiration at `ConsumedAt + maxTTL`, cleanup,
  no second token issuance, and positive requeue before the deadline.
- [x] **LEASE-UNIT-004** Add
  `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption`. Verify that
  an elevated lease with empty status is normalized without preparing any
  ServiceAccount, Secret, or binding.
- [x] **LEASE-UNIT-005** Add `TestLeaseRejectsInvalidTargetAndProfile`.
  Cover missing, inactive, identity-mismatched, and suspended targets, plus
  invalid requester/target, TTL, approval ID, and approval reference. Verify
  terminal failure paths do not prepare resources.
- [x] **LEASE-UNIT-006** Add
  `TestLeaseRejectsExistingResourceShapeMismatch`. Cover temporary binding
  role/subject mismatch, ServiceAccount legacy token references, non-empty
  Secret data/StringData, missing Secret UID, and stable-account
  automount/ownership mismatch. Verify no object is adopted.
- [x] For all P0 lease rejection paths, verify that no TokenRequest is called,
  no Secret data is read, and documented Warning Events are emitted.

### Broker HTTP and interface boundaries

- [x] **BROKER-HTTP-001** Add
  `TestInternalApproveRejectsUnauthenticatedOrInvalidClients` in
  `pkg/broker`. Cover missing, untrusted, expired, and wrong-key-usage client
  certificates, plus nil internal CA. Verify the endpoint rejects the request
  and creates no lease.
- [x] **BROKER-HTTP-002** Add `TestInternalApproveValidatesAndPersistsRequest`.
  Cover method, malformed/unknown/multiple JSON values, invalid approval
  ID/reason/TTL/identity, missing or suspended target, Create failure, and
  Status.Update failure. Verify safe status codes, no internal error leakage,
  and no usable partial approval.
- [x] **BROKER-HTTP-003** Add
  `TestInternalApproveBindsApprovalIDToOriginalRequest`. Verify first response
  `201`, identical retry returns the same reference, changed target/TTL/reason
  returns `409`, and concurrent submission persists only one approval.
- [x] **BROKER-HTTP-004** Add
  `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState`. Cover other-user
  redemption, requester/target mismatch, invalid or expired reference, wrong
  profile/namespace, invalid resource references, and replay. Verify
  TokenIssuer is not called.
- [x] **BROKER-HTTP-005** Add
  `TestElevatedRedeemValidatesTokenIssuerResult`. Cover empty, expired, or
  over-TTL tokens, missing audience, issuer failure, and status-recording
  failure. Verify fail-closed response behavior and preserved consumed replay
  barrier.
- [x] **BROKER-IF-001** Add `TestKubernetesTokenIssuerValidatesTokenReview` in
  `pkg/broker`. Cover TokenRequest error/empty response, TokenReview error,
  unauthenticated result, and audience mismatch. Verify exact namespace,
  ServiceAccount, audience, and bound Secret UID inputs.
- [x] **BROKER-IF-002** Add `TestLogAuditSinkWritesAtomicNonSecretEvent`.
  Cover nil writer, canceled context, short writes, writer errors, concurrent
  records, and JSON output. Verify no token, kubeconfig, or Secret data can be
  serialized.
- [x] Add the missing `BrokerHTTPClient` HTTP `201 Created` contract test in
  `pkg/approvaladapter/client_test.go`; also cover malformed/unknown/oversized
  responses, cancellation, transport errors, and request secret-field absence.

## P1: Wiring, Resilience, And Contract Edges

### Controller wiring and scanner

- [x] Cover `InternalUserReconciler.SetupWithManager` defaults, recorder
  initialization, and InternalUser/ServiceAccount/ClusterRoleBinding watches.
- [x] Cover `mapManagedInternalUser` for missing labels, valid labels, and
  unrelated objects.
- [x] Cover `CredentialLeaseReconciler.SetupWithManager` defaults, scanner
  registration failure, namespace predicates, managed-resource predicates, and
  scan-channel mapping.
- [x] Cover `mapManagedLease` and `mapInternalUserToLeases` for empty labels,
  wrong object types, matching target identity, list failure, and namespace
  preservation.
- [x] Extend scanner tests for cancellation, list failure, full event channel,
  and zero/negative interval behavior.

### Broker configuration and HTTP behavior

- [x] Cover `NewServer`/`normalizeConfig` required dependencies and fields,
  defaults, NaN/Inf/negative rate limits, invalid source-IP policy, and
  HTTPS-only cluster server. Verify defaults on the returned server.
- [x] Cover `Handler` health-check bypass, audit failure response suppression
  for credential-producing paths, final audit status/result, and source IP.
- [x] Cover duplicate Authorization headers, Bearer parsing, invalid
  principals, disallowed issuers, and source-IP rejection in
  `authenticateHTTP`.
- [x] Cover `handleLease` malformed paths, GET/revoke methods, NotFound/API
  errors, requester/admin authorization, idempotent revoke, and audit fields.
- [x] Cover timeout, cancellation, NotFound/API errors, conflicts, stable versus
  temporary references, and concurrent updates in `waitPrepared`,
  `validatePrepared`, `markConsumed`, `markIssued`, and `revoke`.
- [x] Extend `SourceIPPolicy` tests for IPv4/IPv6, host:port and bare addresses,
  duplicate/whitespace-padded headers, nil CIDRs, and CIDR boundaries.

### Approval adapter interfaces

- [x] Extend `Notifier` contract tests for cancellation, delivery errors,
  repeated notification retry, and reference-only metadata. Use an in-memory
  test double at the adapter boundary; protocol-specific tests belong to the
  selected concrete notifier implementation.
- [x] Extend `ApprovalSource` tests for not-found, non-APPROVED, malformed,
  oversized, and API-error responses. Verify a production source uses
  authoritative instance data rather than callback fields.
- [x] Extend `mock.Poll`/`processApproval` tests for source/approver/notifier
  errors, canceled context, closed/empty channels, and retries.
- [x] Add a fixture with `InitiatorID != TargetSubject`. Resolve the target from
  authoritative data, or explicitly document and test why the initiator is the
  target. Do not leave this contract implicit.

## P0 Integration Test

- [x] Add `TestApprovalAdapterToBrokerServerE2E`, preferably under
  `pkg/approvaladapter/mock` or a dedicated adapter integration package. Reuse
  `MockServer`, `MockSource`, `BrokerHTTPClient`, and an in-memory `Notifier`
  test double, but route the client to the real `broker.Server.Handler()` over
  TLS.
- [x] Use a client certificate signed by `InternalClientCA` and verify actual
  internal mTLS authentication.
- [x] Verify external approval lookup, Broker `201`, persisted
  `AwaitingRedemption` lease, idempotent retry, and reference-only response.
- [x] Run the real `CredentialLeaseReconciler` against the same fake client and
  verify `Prepared` status, resource references, labels, disabled automount,
  empty Secret data, and Secret UID.
- [x] Redeem through the real elevated endpoint with a static authenticated
  target and recording TokenIssuer. Verify one token call, `Issued` status,
  replay rejection, and different-subject rejection before TokenIssuer.
- [x] Capture the notification and verify the same reference is delivered with
  no token, kubeconfig, or Secret data.

## Acceptance And Release Checks

- [x] Add `TestEnvtestKubernetesTokenIssuerResponseLoss` as a separate
  acceptance-tagged test using envtest/Kubernetes and the real
  `KubernetesTokenIssuer`; the harness never reads Secret data or persists the
  returned token.
- [x] Run the focused controller, scanner, Broker, and approval adapter tests
  after each P0 batch.
- [x] Run `go test -race` for Broker and adapter packages after concurrency and
  retry tests are added.
- [x] Rerun `go test ./...` after existing envtest/etcd, default-namespace,
  and legacy fixture failures are fixed.
- [x] Update the coverage gap document with completed test names and commands.
- [ ] Update acceptance documents only when the corresponding test-cluster or
  live external-system evidence exists; unit/integration completion alone is
  not live acceptance evidence.

## Verification

The completed P0 items were verified with:

```sh
go test ./controllers/internalcredentialstest -run '^TestInternalUser' -count=1 -v
go test ./controllers/internalcredentialstest -run '^(TestBaseLease|TestIssuedLease|TestConsumedLease|TestApprovedLease|TestLeaseRejects)' -count=1 -v
go test ./pkg/broker -run '^(TestInternalApprove|TestElevatedRedeem|TestKubernetesTokenIssuer|TestLogAuditSink)' -count=1 -v
go test ./pkg/approvaladapter -run '^TestBrokerHTTPClient' -count=1 -v
go test ./pkg/approvaladapter/mock -run '^(TestApprovalAdapterToBrokerServerE2E|TestProcessApprovalUsesAuthoritativeTarget)' -count=1 -v
```

These commands run from `controllers/user`. They do not cover live acceptance
evidence. P1 deterministic coverage was additionally verified with:

```sh
go test ./controllers -run 'Test(InternalUserSetup|InternalUserMap|CredentialLeaseSetup|CredentialLeaseMap|CredentialLeaseScanner)' -count=1 -v
go test ./controllers/internalcredentialstest ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
go test -race ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
```

The acceptance-tagged envtest case was additionally verified with:

```sh
GOTOOLCHAIN=go1.25.0 \
KUBEBUILDER_ASSETS="$(./bin/setup-envtest use -i -p path 1.32.0)" \
USE_EXISTING_CLUSTER=false \
go test -tags=acceptance ./pkg/broker -run '^TestEnvtestKubernetesTokenIssuerResponseLoss$' -count=1 -v
```

The complete suite was then verified with:

```sh
GOTOOLCHAIN=go1.25.0 \
KUBEBUILDER_ASSETS="$(./bin/setup-envtest use -i -p path 1.32.0)" \
USE_EXISTING_CLUSTER=false \
go test ./... -count=1
```

These commands pass. The remaining unchecked item is live external-system
evidence, which is outside this local test suite.

## Recommended Order

1. P1 controller wiring, scanner, configuration, and HTTP boundary cases.
2. P1 Broker state-transition, source-IP, audit, and adapter interface cases.
3. Live acceptance and full-suite release checks.
