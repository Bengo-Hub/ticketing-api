package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/modules/rbac"
	"github.com/bengobox/ticketing-service/internal/platform/entitlement"
)

// UserProvisioner is the part of rbac.Service the auth event consumer needs.
type UserProvisioner interface {
	SyncFromEvent(ctx context.Context, id rbac.Identity) error
	FindUser(ctx context.Context, tenantID, authUserID uuid.UUID) (*rbac.User, error)
	UserTenants(ctx context.Context, authUserID uuid.UUID) ([]uuid.UUID, error)
	DeactivateMember(ctx context.Context, tenantID, authUserID uuid.UUID) (bool, error)
}

// AuthEventHandler keeps ticketing users and agent profiles in step with auth-api user events.
//
//   - auth.user.created and auth.user.updated provision a staff member ahead of their first
//     sign-in, only when the event concerns ticketing (shared-events UserRelevance: auth-api's
//     services list names ticketing, or without a list an admin role) and the tenant's plan
//     includes ticketing. An update also refreshes a person ticketing already knows.
//   - An auth.user event whose services list leaves ticketing out deactivates the person here.
//   - auth.user.deleted (every tenant in tenant_ids) and auth.user.deactivated (every tenant
//     ticketing knows the account in) deactivate the agent profile and the ticketing user.
//
// Everyone skipped here is still provisioned on their first sign-in, so nobody who uses ticketing
// is locked out. Every lookup is scoped to a tenant.
type AuthEventHandler struct {
	users        UserProvisioner
	entitlements entitlement.Checker
	relevance    eventslib.UserRelevance
	logger       *zap.Logger
}

// NewAuthEventHandler creates the handler. entitlements may be nil (every tenant counts as
// entitled, as when subscriptions-api is not wired).
func NewAuthEventHandler(users UserProvisioner, entitlements entitlement.Checker, logger *zap.Logger) *AuthEventHandler {
	return &AuthEventHandler{
		users:        users,
		entitlements: entitlements,
		relevance:    eventslib.UserRelevance{Service: entitlement.ServiceTag},
		logger:       logger.Named("identity.auth_events"),
	}
}

// authUserEvent represents the shared-events envelope for auth user events.
type authUserEvent struct {
	EventType     string         `json:"event_type"`
	AggregateType string         `json:"aggregate_type"`
	TenantID      uuid.UUID      `json:"tenant_id"`
	Payload       map[string]any `json:"payload"`
}

// authJITQueue is the core-NATS deliver group shared by every subscription, so each event is
// handled by one replica.
const authJITQueue = "ticketing-auth-jit"

// handlers maps each auth.user subject to its handler.
func (h *AuthEventHandler) handlers() map[string]func(context.Context, *authUserEvent) error {
	return map[string]func(context.Context, *authUserEvent) error{
		"auth.user.created":     h.handleUserCreated,
		"auth.user.updated":     h.handleUserUpdated,
		"auth.user.deleted":     h.handleUserDeleted,
		"auth.user.deactivated": h.handleUserDeactivated,
	}
}

// SubscribeToAuthEvents subscribes to the auth.user subjects above via core NATS.
func (h *AuthEventHandler) SubscribeToAuthEvents(nc *nats.Conn) error {
	if nc == nil {
		h.logger.Warn("NATS not available, skipping auth event subscription")
		return nil
	}
	subjects := make([]string, 0, 4)
	for subject, handle := range h.handlers() {
		subject, handle := subject, handle
		if _, err := eventslib.QueueSubscribe(h.logger, nc, subject, authJITQueue, func(msg *nats.Msg) {
			var evt authUserEvent
			if err := json.Unmarshal(msg.Data, &evt); err != nil {
				h.logger.Error("failed to unmarshal auth user event", zap.String("subject", subject), zap.Error(err))
				return
			}
			if err := handle(context.Background(), &evt); err != nil {
				h.logger.Error("failed to handle auth user event", zap.String("subject", subject), zap.Error(err))
			}
		}); err != nil {
			return fmt.Errorf("subscribe %s: %w", subject, err)
		}
		subjects = append(subjects, subject)
	}
	h.logger.Info("auth event subscriptions active", zap.Strings("subjects", subjects))
	return nil
}

// identityFromEvent reads the user and tenant an auth user event is about.
func identityFromEvent(evt *authUserEvent) (rbac.Identity, error) {
	authUserID, err := eventUserID(evt)
	if err != nil {
		return rbac.Identity{}, err
	}
	if evt.TenantID == uuid.Nil {
		return rbac.Identity{}, fmt.Errorf("missing tenant_id for user %s", authUserID)
	}
	email, _ := evt.Payload["email"].(string)
	name, _ := evt.Payload["full_name"].(string)
	return rbac.Identity{
		TenantID: evt.TenantID, AuthUserID: authUserID, Email: email, Name: name,
		GlobalRoles: eventslib.PayloadStrings(evt.Payload["roles"]),
	}, nil
}

// eventUserID reads the payload's user_id.
func eventUserID(evt *authUserEvent) (uuid.UUID, error) {
	userIDStr, _ := evt.Payload["user_id"].(string)
	id, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid user_id %q: %w", userIDStr, err)
	}
	return id, nil
}

// provisionable reports whether the event may create a ticketing user: it concerns ticketing,
// the person works the desk, and the tenant's plan includes ticketing.
func (h *AuthEventHandler) provisionable(ctx context.Context, id rbac.Identity, payload map[string]any) bool {
	if !h.relevance.Relevant(ctx, id.TenantID, payload) || !rbac.IsStaffRole(rbac.MapGlobalRoles(id.GlobalRoles)) {
		return false
	}
	if h.entitlements != nil && !h.entitlements.UsesService(ctx, id.TenantID.String(), entitlement.ServiceTag) {
		h.logger.Debug("tenant plan does not include ticketing, user not provisioned",
			zap.String("tenant_id", id.TenantID.String()), zap.String("user_id", id.AuthUserID.String()))
		return false
	}
	return true
}

func (h *AuthEventHandler) handleUserCreated(ctx context.Context, evt *authUserEvent) error {
	id, err := identityFromEvent(evt)
	if err != nil {
		return err
	}
	if h.relevance.Revoked(evt.Payload) {
		return h.deactivate(ctx, id.TenantID, id.AuthUserID, "services list leaves ticketing out")
	}
	// Customers are provisioned on their first sign-in; only staff get a profile ahead of it.
	if !h.provisionable(ctx, id, evt.Payload) {
		return nil
	}
	if err := h.users.SyncFromEvent(ctx, id); err != nil {
		return fmt.Errorf("provision user %s: %w", id.AuthUserID, err)
	}
	h.logger.Info("ticketing user provisioned from auth.user.created",
		zap.String("user_id", id.AuthUserID.String()), zap.String("tenant_id", id.TenantID.String()))
	return nil
}

func (h *AuthEventHandler) handleUserUpdated(ctx context.Context, evt *authUserEvent) error {
	id, err := identityFromEvent(evt)
	if err != nil {
		return err
	}
	if h.relevance.Revoked(evt.Payload) {
		return h.deactivate(ctx, id.TenantID, id.AuthUserID, "services list leaves ticketing out")
	}
	// A staff member newly given ticketing is provisioned; a person ticketing knows is refreshed.
	if h.provisionable(ctx, id, evt.Payload) {
		return h.users.SyncFromEvent(ctx, id)
	}
	u, err := h.users.FindUser(ctx, id.TenantID, id.AuthUserID)
	if err != nil {
		return fmt.Errorf("find ticketing user: %w", err)
	}
	if u == nil {
		return nil
	}
	return h.users.SyncFromEvent(ctx, id)
}

// handleUserDeleted deactivates the person in every tenant the account belonged to: the
// payload's tenant_ids, its primary_tenant_id and the envelope's tenant.
func (h *AuthEventHandler) handleUserDeleted(ctx context.Context, evt *authUserEvent) error {
	authUserID, err := eventUserID(evt)
	if err != nil {
		return err
	}
	tenants := eventTenants(evt, "tenant_ids", "primary_tenant_id")
	return h.deactivateIn(ctx, tenants, authUserID, "account deleted")
}

// handleUserDeactivated deactivates the person everywhere ticketing knows the account: a
// deactivation is account wide, while the event names only the primary tenant.
func (h *AuthEventHandler) handleUserDeactivated(ctx context.Context, evt *authUserEvent) error {
	authUserID, err := eventUserID(evt)
	if err != nil {
		return err
	}
	tenants, err := h.users.UserTenants(ctx, authUserID)
	if err != nil {
		return fmt.Errorf("tenants of user %s: %w", authUserID, err)
	}
	for _, t := range eventTenants(evt, "tenant_id") {
		if !slices.Contains(tenants, t) {
			tenants = append(tenants, t)
		}
	}
	return h.deactivateIn(ctx, tenants, authUserID, "account deactivated")
}

// deactivateIn deactivates the person in each tenant and reports every failure.
func (h *AuthEventHandler) deactivateIn(ctx context.Context, tenants []uuid.UUID, authUserID uuid.UUID, why string) error {
	var errs []error
	for _, tenantID := range tenants {
		if err := h.deactivate(ctx, tenantID, authUserID, why); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (h *AuthEventHandler) deactivate(ctx context.Context, tenantID, authUserID uuid.UUID, why string) error {
	known, err := h.users.DeactivateMember(ctx, tenantID, authUserID)
	if err != nil {
		return fmt.Errorf("deactivate user %s in tenant %s: %w", authUserID, tenantID, err)
	}
	if known {
		h.logger.Info("ticketing user deactivated", zap.String("reason", why),
			zap.String("user_id", authUserID.String()), zap.String("tenant_id", tenantID.String()))
	}
	return nil
}

// eventTenants reads tenant ids from the payload keys (a list or a single id) and the envelope,
// without duplicates or blanks.
func eventTenants(evt *authUserEvent, keys ...string) []uuid.UUID {
	var out []uuid.UUID
	add := func(id uuid.UUID) {
		if id != uuid.Nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, k := range keys {
		for _, s := range eventslib.PayloadStrings(evt.Payload[k]) {
			if id, err := uuid.Parse(s); err == nil {
				add(id)
			}
		}
	}
	add(evt.TenantID)
	return out
}
