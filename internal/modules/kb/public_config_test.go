package kb

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	ratelimit "github.com/Bengo-Hub/shared-ratelimit"
	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"
)

// optsLimiter records the options of every limit check and allows them all.
type optsLimiter struct {
	mu   sync.Mutex
	seen map[string]ratelimit.Options
}

func (o *optsLimiter) Allow(_ context.Context, _ string, opts ratelimit.Options, _ int) (bool, time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen[opts.Name] = opts
	return true, 0
}

type fixedHelpCenter struct{ c HelpCenterConfig }

func (f fixedHelpCenter) HelpCenterConfig(context.Context) HelpCenterConfig { return f.c }

// Without platform settings the public limits are the defaults (120 a minute for reads, 30 an hour
// for votes); with them, the platform values apply and /kb/config answers the article cache time.
func TestPublicLimitsComeFromPlatformSettings(t *testing.T) {
	f, repo := newFixture(1)
	a := f.visible[0]

	build := func(src HelpCenterSource) (http.Handler, *optsLimiter) {
		h := NewHandler(NewService(repo, zap.NewNop()), zap.NewNop())
		h.SetTenantLookup(fakeTenants{"acme": f.tenant.String()})
		lim := &optsLimiter{seen: map[string]ratelimit.Options{}}
		h.SetLimiter(lim)
		if src != nil {
			h.SetHelpCenter(src)
		}
		r := chi.NewRouter()
		r.Route("/{tenant}", h.RegisterPublicRoutes)
		return r, lim
	}

	h, lim := build(nil)
	getJSON(t, h, "/acme/kb/articles", nil)
	post(h, "/acme/kb/articles/"+a.ID.String()+"/vote")
	if got := lim.seen["public-kb-read"]; got.Limit != 120 || got.Window != time.Minute {
		t.Fatalf("default read limit = %+v", got)
	}
	if got := lim.seen["public-kb-vote"]; got.Limit != 30 || got.Window != time.Hour {
		t.Fatalf("default vote limit = %+v", got)
	}
	var cfg struct {
		ArticleCacheSeconds int `json:"article_cache_seconds"`
	}
	if code := getJSON(t, h, "/acme/kb/config", &cfg); code != http.StatusOK || cfg.ArticleCacheSeconds != 60 {
		t.Fatalf("default config = %d %+v", code, cfg)
	}

	h, lim = build(fixedHelpCenter{HelpCenterConfig{ArticleCacheSeconds: 300, ReadPerMinute: 500, SuggestPerMinute: 40, ViewPerMinute: 90, VotePerHour: 5}})
	getJSON(t, h, "/acme/kb/articles", nil)
	getJSON(t, h, "/acme/kb/suggestions?q=printer", nil)
	post(h, "/acme/kb/articles/"+a.ID.String()+"/view")
	post(h, "/acme/kb/articles/"+a.ID.String()+"/vote")
	for name, want := range map[string]int{"public-kb-read": 500, "public-kb-suggest": 40, "public-kb-view": 90, "public-kb-vote": 5} {
		if got := lim.seen[name].Limit; got != want {
			t.Errorf("%s limit = %d, want %d", name, got, want)
		}
	}
	if code := getJSON(t, h, "/acme/kb/config", &cfg); code != http.StatusOK || cfg.ArticleCacheSeconds != 300 {
		t.Fatalf("platform config = %d %+v", code, cfg)
	}
}
