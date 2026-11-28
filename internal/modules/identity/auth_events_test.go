package identity

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/modules/rbac"
)

// fakeUsers records what the handler asked rbac to do.
type fakeUsers struct {
	known       map[uuid.UUID][]uuid.UUID // auth user id to the tenants holding them
	synced      []rbac.Identity
	deactivated [][2]uuid.UUID // tenant, user
}

func (f *fakeUsers) SyncFromEvent(_ context.Context, id rbac.Identity) error {
	f.synced = append(f.synced, id)
	return nil
}

func (f *fakeUsers) FindUser(_ context.Context, tenantID, authUserID uuid.UUID) (*rbac.User, error) {
	if slices.Contains(f.known[authUserID], tenantID) {
		return &rbac.User{TenantID: tenantID, AuthServiceUserID: authUserID}, nil
	}
	return nil, nil
}

func (f *fakeUsers) UserTenants(_ context.Context, authUserID uuid.UUID) ([]uuid.UUID, error) {
	return slices.Clone(f.known[authUserID]), nil
}

func (f *fakeUsers) DeactivateMember(_ context.Context, tenantID, authUserID uuid.UUID) (bool, error) {
	f.deactivated = append(f.deactivated, [2]uuid.UUID{tenantID, authUserID})
	return slices.Contains(f.known[authUserID], tenantID), nil
}

type fakePlans map[string]bool

func (p fakePlans) UsesService(_ context.Context, tenantID, _ string) bool { return p[tenantID] }

func event(tenant, user uuid.UUID, payload map[string]any) *authUserEvent {
	p := map[string]any{"user_id": user.String(), "email": "a@shop.co.ke"}
	for k, v := range payload {
		p[k] = v
	}
	return &authUserEvent{TenantID: tenant, Payload: p}
}

func TestUserCreatedProvisionsOnlyStaffGivenTicketing(t *testing.T) {
	tenant, unpaid := uuid.New(), uuid.New()
	plans := fakePlans{tenant.String(): true}
	cases := []struct {
		name    string
		tenant  uuid.UUID
		payload map[string]any
		want    bool
	}{
		{"staff given ticketing", tenant, map[string]any{"roles": []any{"staff"}, "services": []any{"ticketing"}}, true},
		{"staff given every service", tenant, map[string]any{"roles": []any{"cashier"}, "services": []any{"*"}}, true},
		{"cashier given pos only", tenant, map[string]any{"roles": []any{"cashier"}, "services": []any{"pos"}}, false},
		{"cashier, no services list", tenant, map[string]any{"roles": []any{"cashier"}}, false},
		{"admin, no services list", tenant, map[string]any{"roles": []any{"admin"}}, true},
		{"member given ticketing is a customer", tenant, map[string]any{"roles": []any{"member"}, "services": []any{"ticketing"}}, false},
		{"plan without ticketing", unpaid, map[string]any{"roles": []any{"staff"}, "services": []any{"ticketing"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users := &fakeUsers{}
			h := NewAuthEventHandler(users, plans, zap.NewNop())
			if err := h.handleUserCreated(context.Background(), event(tc.tenant, uuid.New(), tc.payload)); err != nil {
				t.Fatal(err)
			}
			if got := len(users.synced) == 1; got != tc.want {
				t.Errorf("provisioned = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUserUpdatedRevokeAndRefresh(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	users := &fakeUsers{known: map[uuid.UUID][]uuid.UUID{user: {tenant}}}
	h := NewAuthEventHandler(users, fakePlans{tenant.String(): true}, zap.NewNop())
	ctx := context.Background()

	// A services list without ticketing deactivates the person here and provisions nothing.
	if err := h.handleUserUpdated(ctx, event(tenant, user, map[string]any{"roles": []any{"staff"}, "services": []any{"pos"}})); err != nil {
		t.Fatal(err)
	}
	if len(users.deactivated) != 1 || users.deactivated[0] != [2]uuid.UUID{tenant, user} || len(users.synced) != 0 {
		t.Fatalf("revoke: deactivated %v, synced %v", users.deactivated, users.synced)
	}

	// Without a list, a person ticketing knows is refreshed and a stranger is left alone.
	if err := h.handleUserUpdated(ctx, event(tenant, user, map[string]any{"roles": []any{"cashier"}})); err != nil {
		t.Fatal(err)
	}
	if err := h.handleUserUpdated(ctx, event(tenant, uuid.New(), map[string]any{"roles": []any{"cashier"}})); err != nil {
		t.Fatal(err)
	}
	if len(users.synced) != 1 || users.synced[0].AuthUserID != user {
		t.Fatalf("refresh: synced %v", users.synced)
	}

	// A staff member newly given ticketing is provisioned on update.
	newcomer := uuid.New()
	if err := h.handleUserUpdated(ctx, event(tenant, newcomer, map[string]any{"roles": []any{"staff"}, "services": []any{"ticketing"}})); err != nil {
		t.Fatal(err)
	}
	if len(users.synced) != 2 || users.synced[1].AuthUserID != newcomer {
		t.Fatalf("given ticketing: synced %v", users.synced)
	}
}

func TestUserDeletedDeactivatesInEveryTenant(t *testing.T) {
	user, primary, a, b := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	users := &fakeUsers{}
	h := NewAuthEventHandler(users, nil, zap.NewNop())
	evt := &authUserEvent{TenantID: primary, Payload: map[string]any{
		"user_id": user.String(), "email": "gone@shop.co.ke", "primary_tenant_id": primary.String(),
		"tenant_ids": []any{a.String(), b.String(), primary.String()},
	}}
	if err := h.handleUserDeleted(context.Background(), evt); err != nil {
		t.Fatal(err)
	}
	var tenants []uuid.UUID
	for _, d := range users.deactivated {
		if d[1] != user {
			t.Errorf("deactivated user %s", d[1])
		}
		tenants = append(tenants, d[0])
	}
	if len(tenants) != 3 || !slices.Contains(tenants, a) || !slices.Contains(tenants, b) || !slices.Contains(tenants, primary) {
		t.Errorf("tenants %v", tenants)
	}
}

func TestUserDeactivatedCoversEveryKnownTenant(t *testing.T) {
	user, primary, other := uuid.New(), uuid.New(), uuid.New()
	users := &fakeUsers{known: map[uuid.UUID][]uuid.UUID{user: {other}}}
	h := NewAuthEventHandler(users, nil, zap.NewNop())
	evt := &authUserEvent{TenantID: primary, Payload: map[string]any{
		"user_id": user.String(), "tenant_id": primary.String(), "status": "deactivated",
	}}
	if err := h.handleUserDeactivated(context.Background(), evt); err != nil {
		t.Fatal(err)
	}
	if len(users.deactivated) != 2 || users.deactivated[0][0] != other || users.deactivated[1][0] != primary {
		t.Errorf("deactivated %v", users.deactivated)
	}
	if err := h.handleUserDeactivated(context.Background(), &authUserEvent{Payload: map[string]any{"user_id": "nope"}}); err == nil {
		t.Error("an event without a valid user_id must fail")
	}
}

func TestHandlersCoverTheAuthUserSubjects(t *testing.T) {
	h := NewAuthEventHandler(&fakeUsers{}, nil, zap.NewNop())
	for _, s := range []string{"auth.user.created", "auth.user.updated", "auth.user.deleted", "auth.user.deactivated"} {
		if _, ok := h.handlers()[s]; !ok {
			t.Errorf("%s is not consumed", s)
		}
	}
}
