package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/platform/access"
)

// SectionCSAT is the settings section of the satisfaction survey sent when a ticket is resolved.
const SectionCSAT = "csat"

// Keys inside the csat section.
const (
	keyCSATEnabled  = "enabled"
	keyCSATLinkDays = "link_valid_days"
)

// Survey link validity bounds, in days. A tenant that never saved the section gets surveys on and
// a link that works for DefaultCSATLinkDays.
const (
	DefaultCSATLinkDays = 7
	MinCSATLinkDays     = 1
	MaxCSATLinkDays     = 30
)

// ErrCSATLinkDays refuses a link validity outside MinCSATLinkDays to MaxCSATLinkDays.
var ErrCSATLinkDays = fmt.Errorf("settings: link_valid_days must be a whole number from %d to %d", MinCSATLinkDays, MaxCSATLinkDays)

// CSATSettings are a tenant's survey settings.
type CSATSettings struct {
	// Enabled sends a survey email when a ticket with a requester email is resolved. On by default.
	Enabled bool `json:"enabled"`
	// LinkValidDays is how many days the survey link works after the resolve (1 to 30, default 7).
	LinkValidDays int `json:"link_valid_days"`
}

// LinkTTL is how long a survey link works.
func (c CSATSettings) LinkTTL() time.Duration {
	return time.Duration(c.LinkValidDays) * 24 * time.Hour
}

// DefaultCSAT is what a tenant that never saved the section gets.
func DefaultCSAT() CSATSettings {
	return CSATSettings{Enabled: true, LinkValidDays: DefaultCSATLinkDays}
}

// storedCSAT is the section as stored: a key the tenant never saved is nil and takes its default.
type storedCSAT struct {
	Enabled       *bool `json:"enabled"`
	LinkValidDays *int  `json:"link_valid_days"`
}

// csatInput is the PUT body. A missing field keeps its current value.
type csatInput struct {
	Enabled       *bool `json:"enabled"`
	LinkValidDays *int  `json:"link_valid_days"`
}

// CSAT returns the tenant's survey settings with the defaults filled in. A stored validity outside
// the bounds (written before the bounds existed, or by hand) is clamped into them.
func (s *Service) CSAT(ctx context.Context, tenantID uuid.UUID) (CSATSettings, error) {
	out := DefaultCSAT()
	var st storedCSAT
	if _, err := s.store.Section(ctx, tenantID, SectionCSAT, &st); err != nil {
		return out, err
	}
	if st.Enabled != nil {
		out.Enabled = *st.Enabled
	}
	if st.LinkValidDays != nil {
		out.LinkValidDays = min(max(*st.LinkValidDays, MinCSATLinkDays), MaxCSATLinkDays)
	}
	return out, nil
}

// CSATPolicy is what the resolve path needs: whether to send the survey and how long its link
// works. It satisfies tickets.CSATSettings.
func (s *Service) CSATPolicy(ctx context.Context, tenantID uuid.UUID) (bool, time.Duration, error) {
	c, err := s.CSAT(ctx, tenantID)
	return c.Enabled, c.LinkTTL(), err
}

// SetCSAT saves the given survey settings and leaves the other keys and sections as they are.
func (s *Service) SetCSAT(ctx context.Context, tenantID uuid.UUID, enabled *bool, linkValidDays *int) error {
	if linkValidDays != nil && (*linkValidDays < MinCSATLinkDays || *linkValidDays > MaxCSATLinkDays) {
		return ErrCSATLinkDays
	}
	if enabled != nil {
		if err := s.store.PutSectionKey(ctx, tenantID, SectionCSAT, keyCSATEnabled, *enabled); err != nil {
			return err
		}
	}
	if linkValidDays != nil {
		if err := s.store.PutSectionKey(ctx, tenantID, SectionCSAT, keyCSATLinkDays, *linkValidDays); err != nil {
			return err
		}
	}
	return nil
}

// GetCSAT returns the tenant's survey settings.
// @Summary      CSAT survey settings
// @Description  Whether a satisfaction survey is emailed when a ticket is resolved (on by default) and how many days its link works (1 to 30, default 7)
// @Tags         settings
// @Produce      json
// @Param        tenant path string true "Tenant slug"
// @Success      200 {object} CSATSettings
// @Security     BearerAuth
// @Router       /{tenant}/settings/csat [get]
func (h *Handler) GetCSAT(w http.ResponseWriter, r *http.Request) {
	a := access.From(r.Context())
	if a == nil {
		respondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	out, err := h.service.CSAT(r.Context(), a.TenantID)
	if err != nil {
		h.logger.Error("read csat settings", zap.Error(err))
		respondError(w, http.StatusInternalServerError, "failed to read settings")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// PutCSAT saves the tenant's survey settings.
// @Summary      Save CSAT survey settings
// @Description  Turns the resolve survey on or off and sets how many days its link works (1 to 30). A field left out keeps its value. A link already sent keeps the expiry it was issued with.
// @Tags         settings
// @Accept       json
// @Produce      json
// @Param        tenant path string true "Tenant slug"
// @Param        body   body csatInput true "CSAT settings"
// @Success      200 {object} CSATSettings
// @Failure      400 {object} map[string]string
// @Security     BearerAuth
// @Router       /{tenant}/settings/csat [put]
func (h *Handler) PutCSAT(w http.ResponseWriter, r *http.Request) {
	a := access.From(r.Context())
	if a == nil {
		respondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var in csatInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := h.service.SetCSAT(r.Context(), a.TenantID, in.Enabled, in.LinkValidDays); err != nil {
		if errors.Is(err, ErrCSATLinkDays) {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		h.logger.Error("save csat settings", zap.Error(err))
		respondError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	out, err := h.service.CSAT(r.Context(), a.TenantID)
	if err != nil {
		h.logger.Error("read csat settings", zap.Error(err))
		respondError(w, http.StatusInternalServerError, "failed to read settings")
		return
	}
	respondJSON(w, http.StatusOK, out)
}
