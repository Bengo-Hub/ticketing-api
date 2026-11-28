package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/modules/kb"
	"github.com/bengobox/ticketing-service/internal/platform/access"
)

// SectionHelpCenter is the platform settings section of the public help center. It is stored in
// the platform tenant's settings document, so one value applies to every tenant's help center, and
// only a platform owner can change it.
const SectionHelpCenter = "help_center"

// Keys inside the help_center section.
const (
	keyArticleCacheSeconds = "article_cache_seconds"
	keyLimits              = "limits"
)

// Bounds of the help center settings.
const (
	MaxArticleCacheSeconds = 3600
	MinPublicLimit         = 1
	MaxPublicLimit         = 10000
)

// HelpCenterCacheTTL is how long a replica keeps the help center settings in memory, so the public
// routes read the database at most this often. A saved change shows within it on every replica.
const HelpCenterCacheTTL = 30 * time.Second

// ErrHelpCenterInvalid refuses a value outside its bounds.
var ErrHelpCenterInvalid = errors.New("settings: invalid help center settings")

// HelpCenterLimits are the public knowledge base limits, per tenant and client IP.
type HelpCenterLimits struct {
	// ReadPerMinute covers the article list, one article and the categories (default 120).
	ReadPerMinute int `json:"read_per_minute"`
	// SuggestPerMinute covers the suggestions on the public support form (default 60).
	SuggestPerMinute int `json:"suggest_per_minute"`
	// ViewPerMinute covers the view count call made once per page view (default 60).
	ViewPerMinute int `json:"view_per_minute"`
	// VotePerHour covers the "was this helpful" votes (default 30).
	VotePerHour int `json:"vote_per_hour"`
}

// HelpCenterSettings are the platform help center settings.
type HelpCenterSettings struct {
	// ArticleCacheSeconds is how long ticketing-ui's server keeps an article page (0 to 3600,
	// default 60). An edit or an unpublish shows within it.
	ArticleCacheSeconds int              `json:"article_cache_seconds"`
	Limits              HelpCenterLimits `json:"limits"`
}

// DefaultHelpCenter is what applies until the platform owner saves the section.
func DefaultHelpCenter() HelpCenterSettings {
	d := kb.DefaultHelpCenterConfig()
	return HelpCenterSettings{
		ArticleCacheSeconds: d.ArticleCacheSeconds,
		Limits: HelpCenterLimits{
			ReadPerMinute: d.ReadPerMinute, SuggestPerMinute: d.SuggestPerMinute,
			ViewPerMinute: d.ViewPerMinute, VotePerHour: d.VotePerHour,
		},
	}
}

// validate checks every bound and names the first field that is out of it.
func (s HelpCenterSettings) validate() error {
	if s.ArticleCacheSeconds < 0 || s.ArticleCacheSeconds > MaxArticleCacheSeconds {
		return fmt.Errorf("%w: article_cache_seconds must be from 0 to %d", ErrHelpCenterInvalid, MaxArticleCacheSeconds)
	}
	for _, f := range []struct {
		name string
		v    int
	}{
		{"read_per_minute", s.Limits.ReadPerMinute}, {"suggest_per_minute", s.Limits.SuggestPerMinute},
		{"view_per_minute", s.Limits.ViewPerMinute}, {"vote_per_hour", s.Limits.VotePerHour},
	} {
		if f.v < MinPublicLimit || f.v > MaxPublicLimit {
			return fmt.Errorf("%w: limits.%s must be from %d to %d", ErrHelpCenterInvalid, f.name, MinPublicLimit, MaxPublicLimit)
		}
	}
	return nil
}

// helpCenterPatch is the stored section and the PUT body: a missing field keeps its value.
type helpCenterPatch struct {
	ArticleCacheSeconds *int `json:"article_cache_seconds"`
	Limits              *struct {
		ReadPerMinute    *int `json:"read_per_minute"`
		SuggestPerMinute *int `json:"suggest_per_minute"`
		ViewPerMinute    *int `json:"view_per_minute"`
		VotePerHour      *int `json:"vote_per_hour"`
	} `json:"limits"`
}

// apply lays the set fields of p over base.
func (p helpCenterPatch) apply(base HelpCenterSettings) HelpCenterSettings {
	out := base
	if p.ArticleCacheSeconds != nil {
		out.ArticleCacheSeconds = *p.ArticleCacheSeconds
	}
	if l := p.Limits; l != nil {
		set := func(dst *int, v *int) {
			if v != nil {
				*dst = *v
			}
		}
		set(&out.Limits.ReadPerMinute, l.ReadPerMinute)
		set(&out.Limits.SuggestPerMinute, l.SuggestPerMinute)
		set(&out.Limits.ViewPerMinute, l.ViewPerMinute)
		set(&out.Limits.VotePerHour, l.VotePerHour)
	}
	return out
}

// HelpCenter keeps the platform help center settings in the platform tenant's settings document
// and serves them to the public routes from a short in-process cache.
type HelpCenter struct {
	store sectionStore
	// platformTenant resolves the platform tenant's id (auth-api owns tenant ids). It is asked
	// until it answers once, then the id is kept.
	platformTenant func(ctx context.Context) (uuid.UUID, error)
	log            *zap.Logger
	now            func() time.Time

	mu         sync.Mutex
	platformID uuid.UUID
	cached     HelpCenterSettings
	loadedAt   time.Time
}

// NewHelpCenter creates the platform help center settings.
func NewHelpCenter(store sectionStore, platformTenant func(ctx context.Context) (uuid.UUID, error), log *zap.Logger) *HelpCenter {
	return &HelpCenter{store: store, platformTenant: platformTenant, log: log.Named("help-center-settings"), now: time.Now, cached: DefaultHelpCenter()}
}

func (h *HelpCenter) tenant(ctx context.Context) (uuid.UUID, error) {
	h.mu.Lock()
	id := h.platformID
	h.mu.Unlock()
	if id != uuid.Nil {
		return id, nil
	}
	if h.platformTenant == nil {
		return uuid.Nil, errors.New("settings: the platform tenant is not configured")
	}
	id, err := h.platformTenant(ctx)
	if err != nil {
		return uuid.Nil, fmt.Errorf("settings: resolve the platform tenant: %w", err)
	}
	if id == uuid.Nil {
		return uuid.Nil, errors.New("settings: the platform tenant has no id")
	}
	h.mu.Lock()
	h.platformID = id
	h.mu.Unlock()
	return id, nil
}

// Get reads the settings from the store, with the defaults for anything never saved.
func (h *HelpCenter) Get(ctx context.Context) (HelpCenterSettings, error) {
	id, err := h.tenant(ctx)
	if err != nil {
		return DefaultHelpCenter(), err
	}
	var p helpCenterPatch
	if _, err := h.store.Section(ctx, id, SectionHelpCenter, &p); err != nil {
		return DefaultHelpCenter(), err
	}
	return p.apply(DefaultHelpCenter()), nil
}

// Set applies a patch over the stored settings, checks the result and saves it. The cache is
// refreshed with the saved value, so this replica uses it at once.
func (h *HelpCenter) Set(ctx context.Context, p helpCenterPatch) (HelpCenterSettings, error) {
	cur, err := h.Get(ctx)
	if err != nil {
		return HelpCenterSettings{}, err
	}
	next := p.apply(cur)
	if err := next.validate(); err != nil {
		return HelpCenterSettings{}, err
	}
	id, err := h.tenant(ctx)
	if err != nil {
		return HelpCenterSettings{}, err
	}
	if err := h.store.PutSectionKey(ctx, id, SectionHelpCenter, keyArticleCacheSeconds, next.ArticleCacheSeconds); err != nil {
		return HelpCenterSettings{}, err
	}
	if err := h.store.PutSectionKey(ctx, id, SectionHelpCenter, keyLimits, next.Limits); err != nil {
		return HelpCenterSettings{}, err
	}
	h.mu.Lock()
	h.cached, h.loadedAt = next, h.now()
	h.mu.Unlock()
	return next, nil
}

// Current returns the settings from the in-process cache, reloading them once HelpCenterCacheTTL
// has passed. A failed reload is logged and keeps the last good values (the defaults before the
// first load), so a public route never fails because of its settings.
func (h *HelpCenter) Current(ctx context.Context) HelpCenterSettings {
	h.mu.Lock()
	if !h.loadedAt.IsZero() && h.now().Sub(h.loadedAt) < HelpCenterCacheTTL {
		c := h.cached
		h.mu.Unlock()
		return c
	}
	// One reload at a time: the others keep using the current value until it lands.
	h.loadedAt = h.now()
	h.mu.Unlock()

	next, err := h.Get(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.log.Warn("help center settings not read, keeping the last values", zap.Error(err))
		return h.cached
	}
	if verr := next.validate(); verr != nil {
		h.log.Warn("stored help center settings are out of bounds, keeping the last values", zap.Error(verr))
		return h.cached
	}
	h.cached = next
	return next
}

// HelpCenterConfig satisfies kb.HelpCenterSource.
func (h *HelpCenter) HelpCenterConfig(ctx context.Context) kb.HelpCenterConfig {
	c := h.Current(ctx)
	return kb.HelpCenterConfig{
		ArticleCacheSeconds: c.ArticleCacheSeconds,
		ReadPerMinute:       c.Limits.ReadPerMinute,
		SuggestPerMinute:    c.Limits.SuggestPerMinute,
		ViewPerMinute:       c.Limits.ViewPerMinute,
		VotePerHour:         c.Limits.VotePerHour,
	}
}

// GetHelpCenter returns the platform help center settings.
// @Summary      Help center platform settings
// @Description  Platform owner only. The public knowledge base limits per tenant and client IP, and how long the help center page keeps an article on its server. One value applies to every tenant.
// @Tags         settings
// @Produce      json
// @Param        tenant path string true "Tenant slug (the platform owner's)"
// @Success      200 {object} HelpCenterSettings
// @Failure      403 {object} map[string]string
// @Security     BearerAuth
// @Router       /{tenant}/platform/settings/help-center [get]
func (h *Handler) GetHelpCenter(w http.ResponseWriter, r *http.Request) {
	out, err := h.helpCenter.Get(r.Context())
	if err != nil {
		h.logger.Error("read help center settings", zap.Error(err))
		respondError(w, http.StatusInternalServerError, "failed to read settings")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// PutHelpCenter saves the platform help center settings.
// @Summary      Save help center platform settings
// @Description  Platform owner only. article_cache_seconds 0 to 3600; each limit 1 to 10000. A field left out keeps its value. Every replica picks the change up within 30 seconds.
// @Tags         settings
// @Accept       json
// @Produce      json
// @Param        tenant path string true "Tenant slug (the platform owner's)"
// @Param        body   body HelpCenterSettings true "Help center settings"
// @Success      200 {object} HelpCenterSettings
// @Failure      400 {object} map[string]string
// @Failure      403 {object} map[string]string
// @Security     BearerAuth
// @Router       /{tenant}/platform/settings/help-center [put]
func (h *Handler) PutHelpCenter(w http.ResponseWriter, r *http.Request) {
	var in helpCenterPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	out, err := h.helpCenter.Set(r.Context(), in)
	if errors.Is(err, ErrHelpCenterInvalid) {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		h.logger.Error("save help center settings", zap.Error(err))
		respondError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// registerPlatformRoutes mounts the platform owner's settings routes.
func (h *Handler) registerPlatformRoutes(r chi.Router) {
	if h.helpCenter == nil {
		return
	}
	r.Route("/platform/settings/help-center", func(c chi.Router) {
		c.Use(access.RequirePlatformOwner())
		c.Get("/", h.GetHelpCenter)
		c.Put("/", h.PutHelpCenter)
	})
}
