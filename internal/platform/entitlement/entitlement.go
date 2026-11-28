// Package entitlement holds ticketing's plan gate (owner decision 2026-11-17): a tenant's own
// staff writing in the console (JWT or tenant API key on the protected /{tenant} routes) needs a
// plan that includes the ticketing service. Reading existing tickets stays open, so a tenant whose
// plan lapsed or never had ticketing still sees its history. The platform owner and every
// gating-exempt tenant pass. A refusal is auth-client's standard 403 service_not_subscribed body
// (upgrade true, service_tag ticketing), which the UIs turn into the upgrade toast.
//
// Writes that do not come from the tenant's staff are not gated: the S2S create
// (POST /api/v1/internal/tickets from projects QA, Vera and Convert to ticket), the email and
// WhatsApp intake consumers, and the public support portal.
//
// The plan is read from the caller's token where it carries active_service_tags, and from
// subscriptions-api (auth-client's EntitlementClient, cached, open when subscriptions-api cannot
// be reached) where it carries none, such as a tenant API key.
package entitlement

import (
	"context"
	"net/http"
	"strings"

	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// ServiceTag is ticketing's service tag in subscription plans and auth-api's member services list.
const ServiceTag = "ticketing"

// Checker answers whether a tenant's plan covers a service (authclient.EntitlementClient).
type Checker interface {
	UsesService(ctx context.Context, tenantID, serviceTag string) bool
}

// readOnly reports whether a request only reads. Collision presence (POST and DELETE
// .../presence) only tells other agents who is looking at a ticket, so it counts as a read: an
// agent of a lapsed tenant can still open tickets without a refusal on every heartbeat.
func readOnly(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/presence")
}

// RequireForWrites gates the protected routes: reads pass; a write passes when the caller's token
// grants ticketing (authclient.Claims.HasServiceAccess: the service tag, a gating-exempt tenant
// such as the platform owner, or a service account), or when the token carries no service tags
// and checker finds ticketing in the tenant's plan. Anything else is refused by auth-client's
// RequireServiceAccess itself, so the body is the fleet's. A request without claims passes (the
// auth middleware owns authentication).
func RequireForWrites(checker Checker) func(http.Handler) http.Handler {
	refuse := authclient.RequireServiceAccess(ServiceTag)
	return func(next http.Handler) http.Handler {
		refused := refuse(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if readOnly(r) {
				next.ServeHTTP(w, r)
				return
			}
			claims, ok := authclient.ClaimsFromContext(r.Context())
			if !ok || claims.HasServiceAccess(ServiceTag) {
				next.ServeHTTP(w, r)
				return
			}
			if len(claims.ActiveServiceTags) == 0 && checker != nil && checker.UsesService(r.Context(), claims.TenantID, ServiceTag) {
				next.ServeHTTP(w, r)
				return
			}
			refused.ServeHTTP(w, r)
		})
	}
}
