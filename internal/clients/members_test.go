package clients

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

func TestMembersClientAddMember(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/s2s/tenants/"+tenant.String()+"/members" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "svc-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"` + user.String() + `","tenant_id":"` + tenant.String() + `"}`))
	}))
	defer srv.Close()

	c := NewMembersClient(srv.URL+"/", "svc-key", zap.NewNop())
	added, err := c.AddMember(context.Background(), tenant, "new@acme.co.ke", nil)
	if err != nil || added.UserID != user || added.Invited {
		t.Fatalf("added %+v, err %v", added, err)
	}
	if got["email"] != "new@acme.co.ke" || got["service"] != "ticketing" {
		t.Errorf("body %v", got)
	}
	if roles, _ := got["roles"].([]any); len(roles) != 1 || roles[0] != "staff" {
		t.Errorf("empty roles must default to staff: %v", got["roles"])
	}

	if _, err := NewMembersClient(srv.URL, "", zap.NewNop()).AddMember(context.Background(), tenant, "x@y.z", nil); err == nil {
		t.Error("a missing service key must fail before calling auth-api")
	}
	if _, err := NewMembersClient(srv.URL, "wrong", zap.NewNop()).AddMember(context.Background(), tenant, "x@y.z", nil); err == nil {
		t.Error("a refused call must fail")
	}
}

// auth-api's 202 invitation is an invite, not a create; its 409 and 422 refusals come back as
// MemberRefusedError with auth-api's status, code and message; anything else is a plain error.
func TestMembersClientInviteAndRefusals(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	cases := []struct {
		name    string
		status  int
		body    string
		invited bool
		refusal *MemberRefusedError
		fails   bool
	}{
		{name: "invited", status: http.StatusAccepted,
			body:    `{"user_id":"` + user.String() + `","status":"invited","message":"They join once they accept."}`,
			invited: true},
		{name: "invitation pending", status: http.StatusConflict,
			body:    `{"error":"This person was already invited and has not accepted yet.","code":"invitation_pending","details":null}`,
			refusal: &MemberRefusedError{Status: http.StatusConflict, Code: "invitation_pending", Message: "This person was already invited and has not accepted yet."}},
		{name: "member inactive", status: http.StatusConflict,
			body:    `{"error":"This person's membership is suspended.","code":"member_inactive"}`,
			refusal: &MemberRefusedError{Status: http.StatusConflict, Code: "member_inactive", Message: "This person's membership is suspended."}},
		{name: "role not allowed", status: http.StatusUnprocessableEntity,
			body:    `{"error":"These roles cannot be assigned: owner.","code":"role_not_allowed","details":{"roles":["owner"]}}`,
			refusal: &MemberRefusedError{Status: http.StatusUnprocessableEntity, Code: "role_not_allowed", Message: "These roles cannot be assigned: owner."}},
		{name: "other conflict", status: http.StatusConflict, body: `{"error":"x","code":"something_else"}`, fails: true},
		{name: "bad request", status: http.StatusBadRequest, body: `{"error":"x","code":"invalid_request"}`, fails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			added, err := NewMembersClient(srv.URL, "svc-key", zap.NewNop()).AddMember(context.Background(), tenant, "known@acme.co.ke", nil)
			var refused *MemberRefusedError
			switch {
			case tc.refusal != nil:
				if !errors.As(err, &refused) || *refused != *tc.refusal {
					t.Fatalf("err %v, want %+v", err, tc.refusal)
				}
			case tc.fails:
				if err == nil || errors.As(err, &refused) {
					t.Fatalf("err %v, want a plain error", err)
				}
			default:
				if err != nil || added.UserID != user || added.Invited != tc.invited || added.Message == "" {
					t.Fatalf("added %+v, err %v", added, err)
				}
			}
		})
	}
}
