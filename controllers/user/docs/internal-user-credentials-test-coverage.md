# Internal User Credentials Test Coverage Review

Status: P0 and P1 deterministic coverage complete; remaining acceptance
evidence is tracked in the acceptance status document. This is a coverage
review, not an acceptance report or a TODO checklist.

Last verified: 2026-09-11.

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

Deterministic P0 and P1 coverage is complete. It includes dedicated
InternalUser lifecycle tests, direct CredentialLease state-machine tests,
Broker HTTP and interface boundary tests, the real Broker Handler adapter
integration test, and the separate envtest/Kubernetes response-loss test.
The remaining items are live external approval, notification, gateway, and
audit evidence, which are tracked in the acceptance status document.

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

The scan findings have now been implemented and verified: the dedicated
InternalUser lifecycle/error suite, six P0 CredentialLease cases, P0
internal-approval and elevated-redeem negative cases, Kubernetes TokenIssuer
and LogAuditSink interface cases, the HTTP `201` BrokerHTTPClient contract,
the initiator/target-different fixture, the real Broker Handler E2E, and the
P1 wiring, configuration, HTTP, state-helper, source-IP, Notifier,
ApprovalSource, and mock Poll/processApproval cases. The separate
acceptance-tagged envtest case and the complete local suite also pass. Live
external-system evidence remains open and is tracked in
[`internal-user-credentials-acceptance-status.md`](internal-user-credentials-acceptance-status.md).

The tables below preserve the scan record and point to the implemented tests;
they are not an open test backlog.

## P0 Coverage Record: Correctness And Security

### InternalUserReconciler

| ID | Test | Required assertions |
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

| ID | Test | Required assertions |
| --- | --- | --- |
| LEASE-UNIT-001 | `TestBaseLeaseUsesStableServiceAccount` | A valid base-profile lease records the target stable ServiceAccount and bound Secret, creates no temporary ServiceAccount or binding, and sets the expected phase/references. |
| LEASE-UNIT-002 | `TestIssuedLeaseExpiresAndCleansResources` | An `Issued` lease with an expired `ExpirationTimestamp` becomes `Expired`, cleans resources in the documented order, removes its finalizer, and emits no replacement resources. A future expiration returns a bounded positive requeue. |
| LEASE-UNIT-003 | `TestConsumedLeaseExpiresAfterResponseLoss` | A consumed lease with no recorded issuance expires at `ConsumedAt + maxTTL`, uses the injected clock, cleans resources, and does not issue another token. Before the deadline it requeues. |
| LEASE-UNIT-004 | `TestApprovedLeaseWithEmptyPhaseInitializesAwaitingRedemption` | A lease identified by elevated immutable spec is normalized to `AwaitingRedemption` without creating any ServiceAccount, Secret, or binding. |
| LEASE-UNIT-005 | `TestLeaseRejectsInvalidTargetAndProfile` | Missing, inactive, identity-mismatched, and suspended targets follow distinct expected paths; invalid requester/target, TTL, approval ID, and approval reference become terminal failures without resource preparation. |
| LEASE-UNIT-006 | `TestLeaseRejectsExistingResourceShapeMismatch` | Existing temporary binding `roleRef` and subject mismatches, ServiceAccount legacy token references, non-empty Secret data/StringData, missing Secret UID, and stable-account automount/ownership mismatches fail closed and do not adopt the object. |

The implemented P0 assertions include no TokenRequest and no Secret data read.
Error cases verify Warning Events where the reconciler documents them.

### Broker endpoints and interfaces

| ID | Test | Required assertions |
| --- | --- | --- |
| BROKER-HTTP-001 | `TestInternalApproveRejectsUnauthenticatedOrInvalidClients` | Missing client certificate, an untrusted client certificate, wrong key usage, and an expired certificate are rejected. A nil internal CA makes the endpoint unavailable. No lease is created. |
| BROKER-HTTP-002 | `TestInternalApproveValidatesAndPersistsRequest` | Invalid method, malformed/unknown/multiple JSON values, invalid approval ID/reason/TTL/identity, missing target, suspended target, client Create failure, and Status.Update failure return the documented status without leaking Kubernetes errors or creating a usable partial approval. |
| BROKER-HTTP-003 | `TestInternalApproveBindsApprovalIDToOriginalRequest` | The first request returns `201`; an identical retry returns the same reference; a retry with a changed target, TTL, or reason returns `409`; concurrent submissions produce one durable approval. |
| BROKER-HTTP-004 | `TestElevatedRedeemRejectsInvalidIdentityAndPreparedState` | Other-user redemption, requester/target mismatch, expired or malformed reference, wrong profile, wrong namespace, missing/invalid resource references, and already consumed/redeemed state are rejected. TokenIssuer is not called. |
| BROKER-HTTP-005 | `TestElevatedRedeemValidatesTokenIssuerResult` | Empty token, expired token, token outside the TTL window, missing configured audience, issuer failure, and status-recording failure fail closed. The consumed marker remains the replay barrier and no credential response is returned. |
| BROKER-IF-001 | `TestKubernetesTokenIssuerValidatesTokenReview` | TokenRequest error/empty response, TokenReview error, unauthenticated result, and audience mismatch are rejected; the requested namespace, ServiceAccount, audience, and bound Secret UID are passed exactly. |
| BROKER-IF-002 | `TestLogAuditSinkWritesAtomicNonSecretEvent` | Nil writer, canceled context, short writes, writer errors, concurrent records, and JSON output are handled. The serialized event contains only `AuditEvent` fields and no token, kubeconfig, or Secret data. |

The internal approval and elevated redeem negative matrix, along with the
`BrokerHTTPClient` `201 Created` contract, is covered by the tests listed above.

## P1 Coverage Record: Wiring, Resilience, And Contract Edges

### InternalUser and CredentialLease wiring

The following controller tests now cover:

- `controllers/controller_wiring_test.go`: `TestInternalUserSetupWithManagerDefaultsAndWatches`,
  `TestInternalUserMapManagedInternalUserFiltersTypesAndLabels`,
  `TestCredentialLeaseSetupWithManagerDefaultsScannerPredicatesAndMapping`,
  `TestCredentialLeaseSetupWithManagerReturnsScannerRegistrationError`,
  `TestCredentialLeaseMapInternalUserToLeasesMatchesIdentityAndPreservesNamespace`,
  and `TestCredentialLeaseScannerHandlesCancellationListFailureFullChannelAndDefaultIntervals`.

### Broker configuration and HTTP behavior

The following Broker tests now cover:

- `pkg/broker/server_behavior_test.go`: `TestNewServerNormalizesDefaultsAndRejectsInvalidConfiguration`,
  `TestNewServerRejectsNonFiniteAndNegativeRateLimits`,
  `TestHandlerBypassesHealthzAndAuditsRejectedRequests`,
  `TestAuthenticateHTTPValidatesBearerPrincipalIssuerAndSourceIP`,
  `TestHandleLeaseMethodsAuthorizationErrorsAndIdempotentRevoke`,
  `TestBrokerLeaseStateHelpersCoverTimeoutCancellationReferencesAndCAS`,
  `TestBrokerLeaseStateHelpersHandleAPIErrorsAndConcurrentCAS`, and
  `TestSourceIPPolicySupportsIPv4IPv6AddressFormsNilCIDRsAndBoundaries`.

### Approval adapter interfaces

The following adapter tests now cover:

- `pkg/approvaladapter/client_test.go`: `TestBrokerHTTPClientAcceptsCreatedResponse`,
  `TestBrokerHTTPClientRejectsInvalidResponses`,
  `TestBrokerHTTPClientPropagatesCancellationAndTransportErrors`, and
  `TestBrokerHTTPClientSubmitsOnlyApprovalRecord` cover HTTP `201`, malformed or
  unknown responses, oversized responses, cancellation, transport errors,
  endpoint validation, and the absence of token/kubeconfig fields.
- `Notifier` in `pkg/approvaladapter/adapter_test.go`:
  `TestNotifierContractSupportsCancellationDeliveryErrorsRetriesAndReferenceOnlyMetadata`.
- `ApprovalSource` in `pkg/approvaladapter/mock/approval_processing_test.go`:
  `TestMockSourceRejectsNotFoundMalformedOversizedAndAPIErrorResponses`; the
  authoritative target fixture remains `TestProcessApprovalUsesAuthoritativeTarget`.
- `mock.Poll` and `processApproval` in `pkg/approvaladapter/mock/approval_processing_test.go`:
  `TestMockProcessApprovalPropagatesSourceApproverNotifierErrorsAndCancellation`,
  `TestMockPollHandlesClosedEmptyChannelsAndRetriesRepeatedApprovalCodes`, and
  `TestMockPollCancellationStopsAnInFlightApproval`.

The adapter boundary uses an in-memory Notifier test double. Protocol-specific
delivery tests remain the responsibility of the selected concrete notifier.

## P1 Verification

The P1 tests were run from `controllers/user` with:

```sh
go test ./controllers -run 'Test(InternalUserSetup|InternalUserMap|CredentialLeaseSetup|CredentialLeaseMap|CredentialLeaseScanner)' -count=1 -v
go test ./controllers/internalcredentialstest ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
go test -race ./pkg/broker ./pkg/approvaladapter ./pkg/approvaladapter/mock -count=1
```

These commands pass. The acceptance-tagged envtest check and complete
`go test ./...` suite are recorded in the acceptance status document. Live
external-system evidence remains a separate acceptance gate.

## Integration And Acceptance Coverage

`TestApprovalAdapterToBrokerServerE2E` is implemented with the following
composition:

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

The test creates and approves a mock external approval, fetches the
authoritative instance, submits through the real `BrokerHTTPClient` and Broker
handler over mTLS, verifies the persisted `AwaitingRedemption` lease, runs the
real lease reconciler, redeems once, checks replay and different-subject
rejection, and confirms that the notifier receives only the reference and
non-secret metadata.

`TestEnvtestKubernetesTokenIssuerResponseLoss` is the separate
acceptance-tagged test. It uses envtest/Kubernetes and the real
`KubernetesTokenIssuer`; token responses are discarded inside the test process
and Secret data is never read.

## Verification And Limitations

P0 and P1 deterministic coverage is complete. Focused commands are recorded
above; the acceptance status document records the envtest command and the
complete `go test ./...` release-gate command. Coverage commands are not usable
with the local Go 1.25 toolchain because the coverage runtime reports that
`internal/coverage/cfile` cannot find package `testmain`.
