package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	userv1 "github.com/labring/sealos/controllers/user/api/v1"
	"github.com/labring/sealos/controllers/user/pkg/internalcredentials"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestInternalApproveRejectsUnauthenticatedOrInvalidClients(t *testing.T) {
	now := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	pool, validCertificate := testClientIdentity(t)
	invalidUsage := *validCertificate
	invalidUsage.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	expired := *validCertificate
	expired.NotBefore = now.Add(-2 * time.Hour)
	expired.NotAfter = now.Add(-time.Hour)
	tests := []struct {
		name        string
		certificate *x509.Certificate
		wantStatus  int
	}{
		{name: "missing certificate", wantStatus: http.StatusUnauthorized},
		{name: "untrusted certificate", certificate: &x509.Certificate{}, wantStatus: http.StatusUnauthorized},
		{name: "wrong key usage", certificate: &invalidUsage, wantStatus: http.StatusUnauthorized},
		{name: "expired certificate", certificate: &expired, wantStatus: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := p0ApprovalServer(t, now, fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(activeP0User()).Build())
			server.Config.InternalClientCA = pool
			request := httptest.NewRequest(http.MethodPost, "/v1/internal/credentials/approve", strings.NewReader(validApprovalBody()))
			if tt.certificate != nil {
				request.TLS = tlsStateWithCertificate{certificate: tt.certificate}.ConnectionState()
			}
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != tt.wantStatus {
				t.Fatalf("status = %d, body = %s, want %d", response.Code, response.Body.String(), tt.wantStatus)
			}
			leases := &userv1.CredentialLeaseList{}
			if err := server.LeaseClient.List(context.Background(), leases); err != nil {
				t.Fatal(err)
			}
			if len(leases.Items) != 0 {
				t.Fatalf("invalid client created %d leases", len(leases.Items))
			}
		})
	}
}

func TestInternalApproveValidatesAndPersistsRequest(t *testing.T) {
	now := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	pool, certificate := testClientIdentity(t)
	valid := func(t *testing.T, server *Server, body string, method string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "/v1/internal/credentials/approve", strings.NewReader(body))
		request.TLS = tlsStateWithCertificate{certificate: certificate}.ConnectionState()
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		return response
	}
	tests := []struct {
		name   string
		body   string
		method string
	}{
		{name: "malformed JSON", body: "{"},
		{name: "unknown field", body: validApprovalBody()[:len(validApprovalBody())-1] + `,"unknown":"field"}`},
		{name: "multiple JSON values", body: validApprovalBody() + validApprovalBody()},
		{name: "invalid approval ID", body: strings.Replace(validApprovalBody(), "approval-instance", "approval instance", 1)},
		{name: "invalid reason", body: strings.Replace(validApprovalBody(), "approval reason", "", 1)},
		{name: "invalid TTL", body: strings.Replace(validApprovalBody(), "1800", "60", 1)},
		{name: "invalid identity", body: strings.Replace(validApprovalBody(), "https://issuer.example", "http://issuer.example", 1)},
		{name: "missing target", body: `{"approvalID":"approval-instance-1","requestedTTLSeconds":1800,"approvalReason":"approval reason"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := p0ApprovalServer(t, now, fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(activeP0User()).Build())
			server.Config.InternalClientCA = pool
			response := valid(t, server, tt.body, http.MethodPost)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s, want %d", response.Code, response.Body.String(), http.StatusBadRequest)
			}
			if strings.Contains(response.Body.String(), "clusterroles") || strings.Contains(response.Body.String(), "internal-credential") {
				t.Fatalf("response leaks internal error: %s", response.Body.String())
			}
		})
	}

	t.Run("invalid method", func(t *testing.T) {
		server := p0ApprovalServer(t, now, fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(activeP0User()).Build())
		server.Config.InternalClientCA = pool
		response := valid(t, server, "", http.MethodGet)
		if response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
		}
	})

	t.Run("suspended target", func(t *testing.T) {
		user := activeP0User()
		user.Spec.Suspend = true
		server := p0ApprovalServer(t, now, fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(user).Build())
		server.Config.InternalClientCA = pool
		response := valid(t, server, validApprovalBody(), http.MethodPost)
		if response.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body = %s, want %d", response.Code, response.Body.String(), http.StatusForbidden)
		}
	})

	t.Run("create failure", func(t *testing.T) {
		fakeClient := fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(activeP0User()).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.CreateOption) error {
				return errors.New("simulated create backend failure")
			},
		}).Build()
		server := p0ApprovalServer(t, now, fakeClient)
		server.Config.InternalClientCA = pool
		response := valid(t, server, validApprovalBody(), http.MethodPost)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "simulated") {
			t.Fatalf("response = %d %s, want safe service-unavailable response", response.Code, response.Body.String())
		}
	})

	t.Run("status update failure", func(t *testing.T) {
		fakeClient := fake.NewClientBuilder().WithScheme(testScheme()).WithStatusSubresource(&userv1.CredentialLease{}).WithObjects(activeP0User()).WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(_ context.Context, _ client.Client, subResourceName string, _ client.Object, _ ...client.SubResourceUpdateOption) error {
				if subResourceName == "status" {
					return errors.New("simulated status backend failure")
				}
				return nil
			},
		}).Build()
		server := p0ApprovalServer(t, now, fakeClient)
		server.Config.InternalClientCA = pool
		response := valid(t, server, validApprovalBody(), http.MethodPost)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "simulated") {
			t.Fatalf("response = %d %s, want safe service-unavailable response", response.Code, response.Body.String())
		}
	})
}

func TestInternalApproveConcurrentRequestsPersistOneApproval(t *testing.T) {
	now := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	pool, certificate := testClientIdentity(t)
	server := p0ApprovalServer(t, now, fake.NewClientBuilder().WithScheme(testScheme()).WithStatusSubresource(&userv1.CredentialLease{}).WithObjects(activeP0User()).Build())
	server.Config.InternalClientCA = pool
	body := validApprovalBody()
	responses := make(chan *httptest.ResponseRecorder, 2)
	var group sync.WaitGroup
	for i := 0; i < 2; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			request := httptest.NewRequest(http.MethodPost, "/v1/internal/credentials/approve", strings.NewReader(body))
			request.TLS = tlsStateWithCertificate{certificate: certificate}.ConnectionState()
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			responses <- response
		}()
	}
	group.Wait()
	close(responses)
	var references []string
	for response := range responses {
		if response.Code != http.StatusCreated && response.Code != http.StatusOK {
			t.Fatalf("concurrent response = %d, body = %s", response.Code, response.Body.String())
		}
		var approval ApprovalResponse
		if err := json.Unmarshal(response.Body.Bytes(), &approval); err != nil {
			t.Fatal(err)
		}
		references = append(references, approval.ApprovalReference)
	}
	if len(references) != 2 || references[0] == "" || references[0] != references[1] {
		t.Fatalf("concurrent references = %#v, want one shared reference", references)
	}
	leases := &userv1.CredentialLeaseList{}
	if err := server.LeaseClient.List(context.Background(), leases); err != nil {
		t.Fatal(err)
	}
	if len(leases.Items) != 1 {
		t.Fatalf("lease count = %d, want one", len(leases.Items))
	}
}

func TestElevatedRedeemRejectsInvalidIdentityAndPreparedState(t *testing.T) {
	now := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	validReference, err := newApprovalReference(approvalLeaseName("p0-negative"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name          string
		principal     Principal
		mutateLease   func(*userv1.CredentialLease)
		mutatePrepare func(*userv1.CredentialLease)
		reference     string
		wantStatus    int
	}{
		{name: "other user", principal: Principal{Issuer: issuerForP0, Subject: "bob"}, reference: validReference, wantStatus: http.StatusForbidden},
		{name: "requester mismatch", principal: Principal{Issuer: issuerForP0, Subject: "alice"}, mutateLease: func(lease *userv1.CredentialLease) { lease.Spec.Requester.Subject = "admin" }, reference: validReference, wantStatus: http.StatusForbidden},
		{name: "malformed reference", principal: Principal{Issuer: issuerForP0, Subject: "alice"}, reference: "r1.not-a-reference", wantStatus: http.StatusBadRequest},
		{name: "wrong profile", principal: Principal{Issuer: issuerForP0, Subject: "alice"}, mutateLease: func(lease *userv1.CredentialLease) { lease.Spec.Profile = userv1.BaseReadonlyProfile }, reference: validReference, wantStatus: http.StatusForbidden},
		{name: "consumed lease", principal: Principal{Issuer: issuerForP0, Subject: "alice"}, mutateLease: func(lease *userv1.CredentialLease) {
			lease.Status.Phase = userv1.CredentialLeasePrepared
			lease.Status.ConsumedAt = ptr.To(metav1.NewTime(now.Add(-time.Minute)))
		}, reference: validReference, wantStatus: http.StatusConflict},
		{name: "invalid prepared references", principal: Principal{Issuer: issuerForP0, Subject: "alice"}, mutatePrepare: func(lease *userv1.CredentialLease) {
			lease.Status.Phase = userv1.CredentialLeasePrepared
			lease.Status.ServiceAccountRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "ServiceAccount", Namespace: userNSForP0, Name: "wrong"}
			lease.Status.BoundSecretRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "Secret", Namespace: userNSForP0, Name: "secret", UID: "secret-uid"}
			lease.Status.BindingRef = &corev1.ObjectReference{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: "wrong"}
		}, reference: validReference, wantStatus: http.StatusConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lease := p0ApprovalLease(validReference, now)
			if tt.mutateLease != nil {
				tt.mutateLease(lease)
			}
			issuer := &recordingTokenIssuer{result: TokenResult{Token: "must-not-be-issued", Expiration: now.Add(30 * time.Minute), Audiences: []string{"kubernetes.default.svc"}}}
			server := p0RedeemServer(t, now, lease, tt.principal, issuer, tt.mutatePrepare, nil)
			response := p0RedeemRequest(server, tt.principal, tt.reference)
			if response.Code != tt.wantStatus {
				t.Fatalf("status = %d, body = %s, want %d", response.Code, response.Body.String(), tt.wantStatus)
			}
			if issuer.calls != 0 {
				t.Fatalf("TokenIssuer calls = %d, want 0", issuer.calls)
			}
		})
	}

	t.Run("expired reference", func(t *testing.T) {
		lease := p0ApprovalLease(validReference, now)
		lease.Status.ApprovalExpirationTimestamp = ptr.To(metav1.NewTime(now.Add(-time.Minute)))
		issuer := &recordingTokenIssuer{}
		server := p0RedeemServer(t, now, lease, Principal{Issuer: issuerForP0, Subject: "alice"}, issuer, nil, nil)
		response := p0RedeemRequest(server, Principal{Issuer: issuerForP0, Subject: "alice"}, validReference)
		if response.Code != http.StatusConflict || issuer.calls != 0 {
			t.Fatalf("expired response = %d %s, issuer calls = %d", response.Code, response.Body.String(), issuer.calls)
		}
	})
}

func TestElevatedRedeemValidatesTokenIssuerResult(t *testing.T) {
	now := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	reference, err := newApprovalReference(approvalLeaseName("p0-token-result"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		result TokenResult
		err    error
	}{
		{name: "empty token", result: TokenResult{Expiration: now.Add(20 * time.Minute), Audiences: []string{"kubernetes.default.svc"}}},
		{name: "expired token", result: TokenResult{Token: "expired", Expiration: now.Add(-time.Minute), Audiences: []string{"kubernetes.default.svc"}}},
		{name: "over TTL token", result: TokenResult{Token: "too-long", Expiration: now.Add(2 * time.Hour), Audiences: []string{"kubernetes.default.svc"}}},
		{name: "wrong audience", result: TokenResult{Token: "wrong-audience", Expiration: now.Add(20 * time.Minute), Audiences: []string{"other-audience"}}},
		{name: "issuer error", err: errors.New("simulated token issuer failure")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lease := p0ApprovalLease(reference, now)
			issuer := &recordingTokenIssuer{result: tt.result, err: tt.err}
			principal := Principal{Issuer: issuerForP0, Subject: "alice"}
			server := p0RedeemServer(t, now, lease, principal, issuer, nil, nil)
			response := p0RedeemRequest(server, principal, reference)
			if response.Code != http.StatusServiceUnavailable || (tt.result.Token != "" && strings.Contains(response.Body.String(), tt.result.Token)) {
				t.Fatalf("response = %d %s, want safe service-unavailable response", response.Code, response.Body.String())
			}
			if issuer.calls != 1 {
				t.Fatalf("TokenIssuer calls = %d, want 1", issuer.calls)
			}
		})
	}

	t.Run("mark issued status failure", func(t *testing.T) {
		lease := p0ApprovalLease(reference, now)
		issuer := &recordingTokenIssuer{result: TokenResult{Token: "issued-but-not-recorded", Expiration: now.Add(20 * time.Minute), Audiences: []string{"kubernetes.default.svc"}}}
		principal := Principal{Issuer: issuerForP0, Subject: "alice"}
		server := p0RedeemServer(t, now, lease, principal, issuer, nil, func(candidate *userv1.CredentialLease) error {
			if candidate.Status.Phase == userv1.CredentialLeaseIssued {
				return errors.New("simulated issued status failure")
			}
			return nil
		})
		response := p0RedeemRequest(server, principal, reference)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "issued-but-not-recorded") {
			t.Fatalf("response = %d %s, want safe failure", response.Code, response.Body.String())
		}
		if issuer.calls != 1 {
			t.Fatalf("TokenIssuer calls = %d, want 1", issuer.calls)
		}
		current := &userv1.CredentialLease{}
		if err := server.LeaseClient.Get(context.Background(), types.NamespacedName{Namespace: brokerNSForP0, Name: lease.Name}, current); err != nil {
			t.Fatal(err)
		}
		if current.Status.ConsumedAt == nil {
			t.Fatal("consumed marker was lost after status failure")
		}
	})
}

const (
	issuerForP0   = "https://issuer.example"
	userNSForP0   = userv1.InternalUserSystemNamespace
	brokerNSForP0 = userv1.CredentialBrokerNamespace
)

func p0ApprovalServer(t *testing.T, now time.Time, leaseClient client.Client) *Server {
	t.Helper()
	return newTestServer(t, leaseClient, staticAuthenticator{principal: Principal{Issuer: issuerForP0, Subject: "alice"}}, &recordingTokenIssuer{}, now)
}

func validApprovalBody() string {
	return `{"approvalID":"approval-instance-1","target":{"issuer":"https://issuer.example","subject":"alice"},"requestedTTLSeconds":1800,"approvalReason":"approval reason"}`
}

func p0ApprovalLease(reference string, now time.Time) *userv1.CredentialLease {
	leaseName, err := leaseNameFromApprovalReference(reference)
	if err != nil {
		panic(err)
	}
	return &userv1.CredentialLease{
		ObjectMeta: metav1.ObjectMeta{Name: leaseName, Namespace: brokerNSForP0},
		Spec: userv1.CredentialLeaseSpec{
			Target:              userv1.Identity{Issuer: issuerForP0, Subject: "alice"},
			Requester:           userv1.Identity{Issuer: issuerForP0, Subject: "alice"},
			Profile:             userv1.ClusterOpsWriteProfile,
			RequestedTTLSeconds: 1800,
			ApprovalReference:   reference,
			ApprovalID:          "p0-negative",
			ApprovalReason:      "p0 test approval",
		},
		Status: userv1.CredentialLeaseStatus{Phase: userv1.CredentialLeaseAwaitingRedemption, ApprovalExpirationTimestamp: ptr.To(metav1.NewTime(now.Add(time.Hour)))},
	}
}

func p0RedeemServer(t *testing.T, now time.Time, lease *userv1.CredentialLease, principal Principal, tokenIssuer *recordingTokenIssuer, prepareMutation func(*userv1.CredentialLease), statusFailure func(*userv1.CredentialLease) error) *Server {
	t.Helper()
	user := activeP0User()
	client := fake.NewClientBuilder().WithScheme(testScheme()).WithStatusSubresource(&userv1.CredentialLease{}).WithObjects(user, lease).WithInterceptorFuncs(interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, subResourceName string, object client.Object, opts ...client.SubResourceUpdateOption) error {
			if subResourceName == "status" {
				candidate, ok := object.(*userv1.CredentialLease)
				if ok && candidate.Status.Phase == userv1.CredentialLeasePending && candidate.Status.ServiceAccountRef == nil {
					candidate.Status.Phase = userv1.CredentialLeasePrepared
					candidate.Status.ServiceAccountRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "ServiceAccount", Namespace: userNSForP0, Name: internalcredentials.ResourceName("internal-lease", brokerNSForP0, candidate.Name)}
					candidate.Status.BoundSecretRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "Secret", Namespace: userNSForP0, Name: "p0-secret", UID: "p0-secret-uid"}
					candidate.Status.BindingRef = &corev1.ObjectReference{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: internalcredentials.ResourceName("internal-lease-binding", brokerNSForP0, candidate.Name)}
					if prepareMutation != nil {
						prepareMutation(candidate)
					}
				}
				if statusFailure != nil {
					if err := statusFailure(candidate); err != nil {
						return err
					}
				}
			}
			return c.Status().Update(ctx, object, opts...)
		},
	}).Build()
	server := newTestServer(t, client, staticAuthenticator{principal: principal}, tokenIssuer, now)
	return server
}

func p0RedeemRequest(server *Server, principal Principal, reference string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/v1/credentials/elevated/redeem", strings.NewReader(fmt.Sprintf(`{"approvalReference":%q}`, reference)))
	request.RemoteAddr = "127.0.0.1:443"
	request.Header.Set("X-Trusted-Client-IP", "10.1.2.3")
	request.Header.Set("Authorization", "Bearer "+principal.Subject)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

type tlsStateWithCertificate struct {
	certificate *x509.Certificate
}

func (s tlsStateWithCertificate) ConnectionState() *tls.ConnectionState {
	return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{s.certificate}}
}

func activeP0User() *userv1.InternalUser {
	identity := userv1.Identity{Issuer: issuerForP0, Subject: "alice"}
	return &userv1.InternalUser{
		ObjectMeta: metav1.ObjectMeta{Name: internalcredentials.DeriveInternalUserName(identity.Issuer, identity.Subject)},
		Spec:       userv1.InternalUserSpec{Identity: identity, RoleProfile: userv1.BaseReadonlyProfile},
		Status:     userv1.InternalUserStatus{Phase: userv1.InternalUserActive},
	}
}
