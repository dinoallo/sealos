# Internal User Credentials Test Coverage Gaps

Status: scan record. This document records test coverage that should be added;
it is not an acceptance report and does not imply that the listed cases pass.

Last scanned: 2026-09-10.

## Scope

The scan covers:

- [`InternalUserReconciler`](../controllers/internal_user_controller.go)
- [`CredentialLeaseReconciler`](../controllers/credential_lease_controller.go)
- [`broker.Server`](../pkg/broker/server.go), its HTTP endpoints, and the
  `Authenticator`, `TokenIssuer`, and `AuditSink` interfaces
- [`ApprovalSource`](../pkg/approvaladapter/adapter.go), `Approver`,
  `Notifier`, `BrokerHTTPClient`, and the mock external approval system

The gaps are classified by the kind of evidence they provide:

- Unit: deterministic validation of a branch or helper using a fake client.
- HTTP contract: status code, request/response shape, authentication, and
  secret-handling behavior at a handler boundary.
- Integration: multiple real components in one process, with test doubles only
  at external boundaries.
- Acceptance: a live Kubernetes, OIDC, external approval, or notification
  dependency.

## Executive Summary

The highest-value additions are:

1. Add a dedicated `InternalUserReconciler` test suite. The current combined
   fixture pre-creates the base `ClusterRoleBinding`, so it does not prove that
   the Controller can create or safely repair the stable base resources.
2. Add direct coverage for the stable lease path, issued-expiration path, and
   consumed-response-loss path in `CredentialLeaseReconciler`.
3. Replace the approval adapter test's mock Broker handler with the real
   `broker.Server.Handler()` in one HTTP integration test. Keep the mock
   external approval system and an in-memory `Notifier` test double.
4. Add negative tests around identity binding, reference replay, prepared
   resource validation, TokenRequest result validation, status failures, and
   internal mTLS authentication.
5. Add a fixture where the approval initiator and target differ. The current
   mock pipeline maps `ApprovalInstance.InitiatorID` to the Broker target, while
   existing fixtures use the same value for both and therefore hide this risk.

## Current Coverage Snapshot

Existing focused tests include:

- `controllers/internalcredentialstest/controller_test.go`: one combined
  stable/elevated resource test, awaiting-redemption expiry, ownership checks,
  cleanup ordering/failure, and terminal finalizer behavior. It exercises the
  internal-user reconciler indirectly, but is primarily a lease fixture.
- `controllers/credential_lease_scanner_test.go`: periodic scan and recovery
  after a missed watch event.
- `pkg/broker/server_test.go`: base issuance, audit failure, response-loss
  handling, admin authorization, request limits, internal approval persistence,
  dedicated mTLS, elevated redeem, and source-IP checks.
- `pkg/broker/oidc_test.go`: signature/claim validation, algorithm rejection,
  and JWKS outage fail-closed behavior.
- `pkg/approvaladapter/mock/mock_test.go`: mock external approval lifecycle,
  source lookup, adapter pipeline, and poll processing.
- `pkg/approvaladapter/client_test.go` and `adapter_test.go`: HTTPS endpoint
  validation, approval payload filtering, and reference validation. The mock
  pipeline tests exercise delivery through the generic `Notifier` interface.

Since this scan, the current worktree adds and verifies the dedicated
InternalUser lifecycle/error suite, the six P0 CredentialLease cases, the P0
internal-approval and elevated-redeem negative cases, and the Kubernetes
TokenIssuer and LogAuditSink interface cases. Their completion state and
commands are tracked in
[`internal-user-credentials-test-coverage-todo.md`](internal-user-credentials-test-coverage-todo.md).
It also adds the HTTP `201` BrokerHTTPClient contract, the
initiator/target-different fixture, and the real Broker Handler E2E. Live
acceptance evidence and the P1 cases remain open.

This is useful baseline coverage, but it leaves important state transitions and
cross-component contracts untested. A broad acceptance result should not be
used as a substitute for the deterministic cases below.

## Priority P0: Correctness And Security

### InternalUserReconciler

| ID | Suggested test | Required assertions |
| --- | --- | --- |
| IU-001 | `TestInternalUserReconcileCreatesStableResources` | Starting with only the namespace and base `ClusterRole`, reconciliation creates the finalizer, stable ServiceAccount, base `ClusterRoleBinding`, and Active/Ready status. The ServiceAccount has `automountServiceAccountToken=false` and the expected ownership labels. A second reconciliation is idempotent. |
| IU-002 | `TestInternalUserSuspendRevokesLeasesAndRemovesBaseBinding` | Non-terminal leases become `Revoked`; terminal leases are unchanged; the base binding is deleted; status becomes `Suspended` with a Ready=False condition and a positive requeue. |
| IU-003 | `TestInternalUserDeletionWaitsForLeaseFinalizers` | Deletion first requeues while a target lease still has the lease finalizer. Once the lease finalizer is absent, the base binding and stable ServiceAccount are deleted before the InternalUser finalizer is removed. |
| IU-004 | `TestInternalUserRejectsInvalidIdentityAndOwnership` | Invalid role profile, issuer/subject, or derived name fails closed. Existing ServiceAccount and binding objects with wrong controller, user, or UID labels are neither adopted nor deleted. |
| IU-005 | `TestInternalUserRejectsUnsafeStableAccount` | A stable ServiceAccount containing legacy token references is rejected; an existing base binding with an unexpected `roleRef` or subject is rejected without mutation. |

These tests should also cover missing namespace/base role, list errors while
revoking leases, delete errors, finalizer update errors, and status update
errors. The expected behavior when a failure status update itself fails should
be made explicit: several error branches currently ignore the error returned by
`setStatus`, while success and suspend branches return it.

### CredentialLeaseReconciler

| ID | Suggested test | Required assertions |
| --- | --- | --- |
| LEASE-UNIT-001 | `TestBaseLeaseUsesStableServiceAccount` | A valid base-profile lease records the target stable ServiceAccount and bound Secret, creates no temporary ServiceAccount or binding, and sets the expected phase/references. |
| LEASE-UNIT-002 | `TestIssuedLeaseExpiresAndCleansResources` | An `Issued` lease with an expired `ExpirationTimestamp` becomes `Expired`, cleans resources in the documented order, removes its finalizer, and emits no replacement resources. A future expiration returns a bounded positive requeue. |
| LEASE-UNIT-003 | `TestConsumedLeaseExpiresAfterResponseLoss` | A consumed lease with no recorded issuance expires at `ConsumedAt + maxTTL`, uses the injected clock, cleans resources, and does not issue another token. Before the deadline it requeues. |
| LEASE-UNIT-004 | `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption` | A lease identified by elevated immutable spec is normalized to `AwaitingRedemption` without creating any ServiceAccount, Secret, or binding. |
| LEASE-UNIT-005 | `TestLeaseRejectsInvalidTargetAndProfile` | Missing, inactive, identity-mismatched, and suspended targets follow distinct expected paths; invalid requester/target, TTL, approval ID, and approval reference become terminal failures without resource preparation. |
| LEASE-UNIT-006 | `TestLeaseRejectsExistingResourceShapeMismatch` | Existing temporary binding `roleRef` and subject mismatches, ServiceAccount legacy token references, non-empty Secret data/StringData, missing Secret UID, and stable-account automount/ownership mismatches fail closed and do not adopt the object. |

The P0 assertions must include no TokenRequest and no Secret data read. Error
cases should verify Warning Events where the reconciler documents them.

### Broker endpoints and interfaces

| ID | Suggested test | Required assertions |
| --- | --- | --- |
| BROKER-HTTP-001 | `TestInternalApproveRejectsUnauthenticatedOrInvalidClients` | Missing client certificate, an untrusted client certificate, wrong key usage, and an expired certificate are rejected. A nil internal CA makes the endpoint unavailable. No lease is created. |
| BROKER-HTTP-002 | `TestInternalApproveValidatesAndPersistsRequest` | Invalid method, malformed/unknown/multiple JSON values, invalid approval ID/reason/TTL/identity, missing target, suspended target, client Create failure, and Status.Update failure return the documented status without leaking Kubernetes errors or creating a usable partial approval. |
| BROKER-HTTP-003 | `TestInternalApproveBindsApprovalIDToOriginalRequest` | The first request returns `201`; an identical retry returns the same reference; a retry with a changed target, TTL, or reason returns `409`; concurrent submissions produce one durable approval. |
| BROKER-HTTP-004 | `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState` | Other-user redemption, requester/target mismatch, expired or malformed reference, wrong profile, wrong namespace, missing/invalid resource references, and already consumed/redeemed state are rejected. TokenIssuer is not called. |
| BROKER-HTTP-005 | `TestElevatedRedeemValidatesTokenIssuerResult` | Empty token, expired token, token outside the TTL window, missing configured audience, issuer failure, and status-recording failure fail closed. The consumed marker remains the replay barrier and no credential response is returned. |
| BROKER-IF-001 | `TestKubernetesTokenIssuerValidatesTokenReview` | TokenRequest error/empty response, TokenReview error, unauthenticated result, and audience mismatch are rejected; the requested namespace, ServiceAccount, audience, and bound Secret UID are passed exactly. |
| BROKER-IF-002 | `TestLogAuditSinkWritesAtomicNonSecretEvent` | Nil writer, canceled context, short writes, writer errors, concurrent records, and JSON output are handled. The serialized event contains only `AuditEvent` fields and no token, kubeconfig, or Secret data. |

The existing Broker tests cover the main positive paths, but the internal
approval path and elevated redeem path are security boundaries and need the
negative matrix above. `BrokerHTTPClient` also needs a response-status test for
HTTP `201 Created`, because the real first approval response uses `201` while
the current client test primarily exercises `200`.

## Priority P1: Wiring, Resilience, And Contract Edges

### InternalUser and CredentialLease wiring

Add focused tests for:

- `InternalUserReconciler.SetupWithManager`: default namespaces/role, recorder
  initialization, and the InternalUser, ServiceAccount, and ClusterRoleBinding
  watch registrations.
- `InternalUserReconciler.mapManagedInternalUser`: missing label, valid label,
  and unrelated object cases.
- `CredentialLeaseReconciler.SetupWithManager`: default configuration, scanner
  registration failure, namespace predicate, managed-resource predicates, and
  scan channel mapping.
- `mapManagedLease` and `mapInternalUserToLeases`: empty labels, wrong object
  type, target identity matching, list failures, and namespace preservation.
- Scanner cancellation, list failure, full event channel, and zero/negative
  interval behavior. The current scanner tests prove emission and missed-watch
  recovery, but not these failure and backpressure paths.

### Broker configuration and HTTP behavior

Add tests for:

- `NewServer`/`normalizeConfig`: every required dependency and field, default
  values, NaN/Inf/negative rate limits, invalid source-IP policy, and HTTPS-only
  cluster server. Verify that defaults are applied to the returned server.
- `Handler`: health checks bypass authentication/audit/rate limiting, audit
  failure suppresses the buffered response for all credential-producing paths,
  and audit events contain the final status/result and source IP.
- `authenticateHTTP`: duplicate Authorization headers, case-insensitive Bearer
  scheme, malformed bearer values, invalid principal, disallowed issuer, and
  source-IP rejection.
- `handleLease`: malformed paths, GET/revoke method matrix, not-found and API
  errors, requester versus admin authorization, idempotent revoke, and audit
  fields.
- `waitPrepared`, `validatePrepared`, `markConsumed`, `markIssued`, and
  `revoke`: timeout, cancellation, NotFound/API errors, conflict, stable versus
  temporary reference shape, and concurrent update behavior.
- `SourceIPPolicy`: IPv4/IPv6, host:port and bare remote addresses, duplicate or
  whitespace-padded trusted headers, nil CIDR entries, and boundaries at the
  allowed CIDRs.

### Approval adapter interfaces

Add tests for:

- `BrokerHTTPClient`: HTTP `201`, non-JSON/unknown response fields, oversized
  response, request cancellation, transport error, endpoint path/query/fragment
  validation, and no token/kubeconfig fields in the serialized request.
- `Notifier`: context cancellation, delivery error propagation, retry-safe
  repeated notifications, and reference-only notification metadata. Use an
  in-memory test double at the adapter boundary; each concrete notifier owns
  tests for its delivery protocol.
- `ApprovalSource`: not-found, non-APPROVED, malformed, oversized, and API
  error responses. A production source must be tested to use authoritative
  instance data rather than callback-supplied target, TTL, or reason.
- `mock.Poll` and `processApproval`: source/approver/notifier errors, canceled
  context, closed/empty channels, and retry behavior. Add a fixture with
  `InitiatorID != TargetSubject`; either map the target from the authoritative
  form or document why the initiator is intentionally the target.

## Recommended End-To-End Test

The existing `TestIntegrationFullPipeline` is valuable, but its Broker is a
custom `httptest` handler. Add a second test with the following composition:

```text
MockServer (external approval API)
        |
        v
MockSource -> mock.Poll/processApproval -> BrokerHTTPClient
                                             |
                                             v
                                  real broker.Server.Handler()
                                             |
                                             v
                                  fake client + lease reconciler
                                             |
                                  Notifier (test double)
```

Suggested name: `TestApprovalAdapterToBrokerServerE2E`.

The test should:

1. Create a pending approval in `MockServer`, approve it, and fetch the
   authoritative instance through `MockSource`.
2. Submit through the real `BrokerHTTPClient` to the real Broker handler over
   TLS. Use a test client certificate signed by `InternalClientCA`, so the
   internal approval endpoint exercises actual mTLS verification.
3. Assert that the Broker returns `201`, persists an
   `AwaitingRedemption` lease, and returns only the one-time reference and
   non-secret metadata.
4. Run the real `CredentialLeaseReconciler` against the same fake client and
   assert transition to `Prepared`, stable/temporary resource shape, ownership
   labels, disabled ServiceAccount automount, empty Secret data, and recorded
   Secret UID.
5. Call the real elevated redeem endpoint with a static authenticated target
   and recording `TokenIssuer`; assert one token call, `Issued` status, and no
   second call or credential response on replay.
6. Capture the `Notifier` input and assert that it contains the same
   reference and no token, kubeconfig, or Secret data.
7. Repeat the redeem with a different subject and assert rejection before
   TokenIssuer invocation.

For a second acceptance-tagged test, replace the fake client and recording
issuer with envtest/Kubernetes APIs and the real `KubernetesTokenIssuer`. Do not
read Secret data or persist the returned token in the test harness.

## Suggested Execution Order

1. Add the InternalUser lifecycle suite and the two missing lease state-machine
   suites (`Issued` expiry and consumed response loss).
2. Add Broker negative/status/mTLS tests and the `201 Created` client contract.
3. Add mapping, scanner, configuration, audit, TokenIssuer, and notifier edge
   tests.
4. Add `TestApprovalAdapterToBrokerServerE2E` using the real Broker handler.
5. Keep live external approval/notification-provider and full cluster
   evidence as separate acceptance tests. Do not make them prerequisites for
   deterministic unit tests.

## Verification Baseline And Limitation

The scan baseline passed the focused controller, scanner, Broker, and approval
adapter tests available in this worktree. The full suite should still be run
after the existing envtest/etcd, default-namespace, and legacy fixture failures
are addressed. Coverage commands were not usable with the local Go 1.25
toolchain because the coverage runtime reported that `internal/coverage/cfile`
could not find package `testmain`.

This record should be updated when a suggested test is implemented, with the
test name, command, and any remaining acceptance-only evidence clearly
separated.
