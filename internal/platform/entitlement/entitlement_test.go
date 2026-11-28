package entitlement

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// fakeChecker answers from a set of entitled tenants and counts its calls.
type fakeChecker struct {
	entitled map[string]bool
	calls    int
}

func (f *fakeChecker) UsesService(_ context.Context, tenantID, tag string) bool {
	f.calls++
	return tag == ServiceTag && f.entitled[tenantID]
}

func serve(t *testing.T, checker Checker, claims *authclient.Claims, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	h := RequireForWrites(checker)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(method, path, nil)
	if claims != nil {
		req = req.WithContext(authclient.ContextWithClaims(req.Context(), claims))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRequireForWrites(t *testing.T) {
	checker := &fakeChecker{entitled: map[string]bool{"t-api": true}}
	noTicketing := &authclient.Claims{TenantID: "t1", ActiveServiceTags: []string{"pos"}}
	withTicketing := &authclient.Claims{TenantID: "t2", ActiveServiceTags: []string{"pos", "ticketing"}}
	platform := &authclient.Claims{TenantID: "codevertex", IsPlatformOwner: true}

	cases := []struct {
		name   string
		claims *authclient.Claims
		method string
		path   string
		want   int
	}{
		{"read without ticketing", noTicketing, http.MethodGet, "/api/v1/acme/tickets", http.StatusNoContent},
		{"write without ticketing", noTicketing, http.MethodPost, "/api/v1/acme/tickets", http.StatusForbidden},
		{"delete without ticketing", noTicketing, http.MethodDelete, "/api/v1/acme/tickets/1", http.StatusForbidden},
		{"presence without ticketing", noTicketing, http.MethodPost, "/api/v1/acme/tickets/1/presence", http.StatusNoContent},
		{"write with ticketing", withTicketing, http.MethodPut, "/api/v1/acme/tickets/1", http.StatusNoContent},
		{"platform owner", platform, http.MethodPost, "/api/v1/acme/tickets", http.StatusNoContent},
		{"service account", &authclient.Claims{TenantID: "t1", IsService: true}, http.MethodPost, "/x", http.StatusNoContent},
		{"tenant API key, plan has ticketing", &authclient.Claims{TenantID: "t-api"}, http.MethodPost, "/x", http.StatusNoContent},
		{"tenant API key, plan lacks ticketing", &authclient.Claims{TenantID: "t-other"}, http.MethodPost, "/x", http.StatusForbidden},
		{"no claims", nil, http.MethodPost, "/x", http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(t, checker, tc.claims, tc.method, tc.path)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
			if tc.want != http.StatusForbidden {
				return
			}
			// The fleet's subscription 403, which the UIs show as the upgrade toast.
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != "service_not_subscribed" || body["upgrade"] != true || body["service_tag"] != ServiceTag {
				t.Errorf("body %v", body)
			}
		})
	}

	// A token that names its tags is trusted; subscriptions-api is asked only when it names none.
	checker.calls = 0
	serve(t, checker, noTicketing, http.MethodPost, "/x")
	if checker.calls != 0 {
		t.Errorf("a token with service tags asked subscriptions-api %d times", checker.calls)
	}
}
