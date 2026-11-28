package rbac

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// DeactivateMember drops the agent profile and marks the user inactive, keeping their roles; the
// next sign-in brings both back. A person ticketing never knew reports false.
func TestDeactivateMember(t *testing.T) {
	s, repo := newTestService()
	ctx := context.Background()
	tenant, other, authUser := uuid.New(), uuid.New(), uuid.New()
	signIn(t, s, tenant, authUser, "staff")
	signIn(t, s, other, authUser, "staff")
	if repo.agents[authUser] != "agent" {
		t.Fatalf("staff sign-in gave agent role %q", repo.agents[authUser])
	}

	tenants, err := s.UserTenants(ctx, authUser)
	if err != nil || len(tenants) != 2 {
		t.Fatalf("tenants %v, %v", tenants, err)
	}

	known, err := s.DeactivateMember(ctx, tenant, authUser)
	if err != nil || !known {
		t.Fatalf("deactivate: known %v, err %v", known, err)
	}
	u, _ := repo.FindUser(ctx, tenant, authUser)
	if u.Status != UserStatusInactive || u.SyncStatus != SyncStatusDeactivated {
		t.Errorf("user after deactivation: %+v", u)
	}
	if _, ok := repo.agents[authUser]; ok {
		t.Error("the agent profile is still active")
	}
	if roles, _ := s.GetUserRoles(ctx, tenant, authUser); len(roles) == 0 {
		t.Error("deactivation must keep the roles for a later return")
	}
	if u, _ := repo.FindUser(ctx, other, authUser); u.Status != UserStatusActive {
		t.Error("another tenant's user was touched")
	}

	// Signing in again (auth-api let the person back in) restores the user and the agent.
	signIn(t, s, tenant, authUser, "staff")
	if u, _ := repo.FindUser(ctx, tenant, authUser); u.Status != UserStatusActive || repo.agents[authUser] != "agent" {
		t.Errorf("after sign-in: %+v, agent %q", u, repo.agents[authUser])
	}

	if known, err := s.DeactivateMember(ctx, tenant, uuid.New()); err != nil || known {
		t.Errorf("stranger: known %v, err %v", known, err)
	}
}
