package clients

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// MembersClient adds people to a tenant through auth-api's S2S member endpoint,
// POST /api/v1/s2s/tenants/{tenant_id}/members (X-API-Key with INTERNAL_SERVICE_KEY). auth-api
// finds or creates the SSO account by email and adds the membership. A new account joins at once
// and auth-api publishes auth.user.created; an existing account is invited and joins once its
// owner accepts. The call is a plain POST, so the shared client sends it once.
type MembersClient struct {
	apiKey string
	client *serviceclient.Client
	logger *zap.Logger
}

// NewMembersClient creates the client. apiKey is the shared INTERNAL_SERVICE_KEY.
func NewMembersClient(authServiceURL, apiKey string, logger *zap.Logger) *MembersClient {
	log := logger.Named("members-client")
	cfg := serviceclient.DefaultConfig(strings.TrimSuffix(authServiceURL, "/"), "ticketing-service", log)
	cfg.Timeout = 10 * time.Second
	return &MembersClient{apiKey: apiKey, client: serviceclient.New(cfg), logger: log}
}

// MemberAdd is auth-api's answer to a member add. Invited is true when the email belongs to an
// existing account: auth-api emailed the person an invitation and they join once they accept.
type MemberAdd struct {
	UserID  uuid.UUID
	Invited bool
	// Message is auth-api's sentence for the admin (set on an invitation).
	Message string
}

// MemberRefusedError is auth-api refusing a member add for a reason the admin can act on:
// 409 invitation_pending or member_inactive, 422 role_not_allowed. Status, Code and Message are
// auth-api's own and are passed on to the caller as they are.
type MemberRefusedError struct {
	Status  int
	Code    string
	Message string
}

func (e *MemberRefusedError) Error() string {
	return fmt.Sprintf("members: auth-api refused the add (%d %s): %s", e.Status, e.Code, e.Message)
}

// memberRefusals are the auth-api refusals passed on to the admin, by status and code.
var memberRefusals = map[int]map[string]bool{
	http.StatusConflict:            {"invitation_pending": true, "member_inactive": true},
	http.StatusUnprocessableEntity: {"role_not_allowed": true},
}

type memberResponse struct {
	UserID  string `json:"user_id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type memberErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"error"`
}

// AddMember makes the person with this email a member of the tenant. Empty roles means auth's
// default (staff). A service add merges the roles sent into an existing membership's roles, so
// it never takes a role away. A refusal the admin can act on comes back as *MemberRefusedError;
// any other failure is a plain error.
func (c *MembersClient) AddMember(ctx context.Context, tenantID uuid.UUID, email string, roles []string) (MemberAdd, error) {
	if c.apiKey == "" {
		return MemberAdd{}, errors.New("members: INTERNAL_SERVICE_KEY is not configured")
	}
	if tenantID == uuid.Nil {
		return MemberAdd{}, errors.New("members: tenant id is required")
	}
	if len(roles) == 0 {
		roles = []string{"staff"}
	}
	body := map[string]any{"email": email, "roles": roles, "service": "ticketing"}
	path := fmt.Sprintf("/api/v1/s2s/tenants/%s/members", tenantID)
	resp, err := c.client.Post(ctx, path, body, map[string]string{"X-API-Key": c.apiKey})
	if err != nil {
		return MemberAdd{}, fmt.Errorf("members: add: %w", err)
	}
	if !resp.IsSuccess() {
		var refusal memberErrorResponse
		_ = resp.DecodeJSON(&refusal)
		if memberRefusals[resp.StatusCode][refusal.Code] {
			return MemberAdd{}, &MemberRefusedError{Status: resp.StatusCode, Code: refusal.Code, Message: refusal.Message}
		}
		c.logger.Warn("auth-api refused the member add", zap.Int("status", resp.StatusCode), zap.String("code", refusal.Code))
		return MemberAdd{}, fmt.Errorf("members: add: status %d", resp.StatusCode)
	}
	var member memberResponse
	if err := resp.DecodeJSON(&member); err != nil {
		return MemberAdd{}, fmt.Errorf("members: decode: %w", err)
	}
	id, err := uuid.Parse(member.UserID)
	if err != nil {
		return MemberAdd{}, fmt.Errorf("members: invalid user_id in response: %w", err)
	}
	return MemberAdd{
		UserID:  id,
		Invited: resp.StatusCode == http.StatusAccepted && member.Status == "invited",
		Message: member.Message,
	}, nil
}
