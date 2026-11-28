package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/platform/access"
)

var platformTenant = uuid.MustParse("0b9d6c1e-7f3a-4d2b-8e5c-1a2b3c4d5e6f")

// countingStore counts section reads and can fail them.
type countingStore struct {
	*memStore
	reads   int
	readErr error
	tenants []uuid.UUID
}

func (c *countingStore) Section(ctx context.Context, tenantID uuid.UUID, name string, into any) (bool, error) {
	c.reads++
	c.tenants = append(c.tenants, tenantID)
	if c.readErr != nil {
		return false, c.readErr
	}
	return c.memStore.Section(ctx, tenantID, name, into)
}

func newHelpCenterRig() (*HelpCenter, *countingStore, *time.Time) {
	store := &countingStore{memStore: newMemStore()}
	hc := NewHelpCenter(store, func(context.Context) (uuid.UUID, error) { return platformTenant, nil }, zap.NewNop())
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	hc.now = func() time.Time { return now }
	return hc, store, &now
}

// The defaults are today's values; a save is stored under the platform tenant and checked.
func TestHelpCenterDefaultsAndSave(t *testing.T) {
	hc, store, _ := newHelpCenterRig()
	got, err := hc.Get(context.Background())
	if err != nil || got != DefaultHelpCenter() {
		t.Fatalf("defaults = %+v %v", got, err)
	}
	if d := DefaultHelpCenter(); d.ArticleCacheSeconds != 60 || d.Limits.ReadPerMinute != 120 ||
		d.Limits.SuggestPerMinute != 60 || d.Limits.ViewPerMinute != 60 || d.Limits.VotePerHour != 30 {
		t.Fatalf("defaults changed: %+v", d)
	}

	var p helpCenterPatch
	_ = json.Unmarshal([]byte(`{"article_cache_seconds":300,"limits":{"vote_per_hour":10}}`), &p)
	saved, err := hc.Set(context.Background(), p)
	if err != nil || saved.ArticleCacheSeconds != 300 || saved.Limits.VotePerHour != 10 || saved.Limits.ReadPerMinute != 120 {
		t.Fatalf("saved = %+v %v", saved, err)
	}
	for _, id := range store.tenants {
		if id != platformTenant {
			t.Fatalf("read under tenant %s, want the platform tenant", id)
		}
	}
	if c := hc.HelpCenterConfig(context.Background()); c.ArticleCacheSeconds != 300 || c.VotePerHour != 10 {
		t.Fatalf("config after save = %+v", c)
	}

	for _, body := range []string{`{"article_cache_seconds":-1}`, `{"article_cache_seconds":3601}`, `{"limits":{"read_per_minute":0}}`, `{"limits":{"suggest_per_minute":10001}}`} {
		var bad helpCenterPatch
		_ = json.Unmarshal([]byte(body), &bad)
		if _, err := hc.Set(context.Background(), bad); !errors.Is(err, ErrHelpCenterInvalid) {
			t.Errorf("%s: err %v, want ErrHelpCenterInvalid", body, err)
		}
	}
	if got, _ := hc.Get(context.Background()); got.ArticleCacheSeconds != 300 {
		t.Fatalf("a refused save changed the settings: %+v", got)
	}
}

// The public routes read the store at most once per cache period, and a failed read keeps the
// last good values.
func TestHelpCenterCacheAndFailure(t *testing.T) {
	hc, store, now := newHelpCenterRig()
	store.doc[SectionHelpCenter] = map[string]any{keyArticleCacheSeconds: 120}

	if c := hc.Current(context.Background()); c.ArticleCacheSeconds != 120 {
		t.Fatalf("first read = %+v", c)
	}
	hc.Current(context.Background())
	if store.reads != 1 {
		t.Fatalf("reads within the cache period = %d, want 1", store.reads)
	}

	store.readErr = errors.New("database down")
	*now = now.Add(HelpCenterCacheTTL)
	if c := hc.Current(context.Background()); c.ArticleCacheSeconds != 120 {
		t.Fatalf("after a failed read = %+v, want the last good values", c)
	}
	if store.reads != 2 {
		t.Fatalf("reads = %d, want 2", store.reads)
	}
}

// An unknown platform tenant leaves the defaults in force.
func TestHelpCenterWithoutPlatformTenant(t *testing.T) {
	hc := NewHelpCenter(newMemStore(), func(context.Context) (uuid.UUID, error) { return uuid.Nil, errors.New("not found") }, zap.NewNop())
	if c := hc.Current(context.Background()); c != DefaultHelpCenter() {
		t.Fatalf("current = %+v, want the defaults", c)
	}
}

// Only a platform owner reaches the routes: a tenant admin with every permission is refused.
func TestHelpCenterRoutesArePlatformOwnerOnly(t *testing.T) {
	hc, _, _ := newHelpCenterRig()
	h := NewHandler(NewService(newMemStore()), nil, zap.NewNop())
	h.SetHelpCenter(hc)
	r := chi.NewRouter()
	r.Route("/{tenant}", h.RegisterRoutes)

	call := func(a *access.Access, method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/codevertex/platform/settings/help-center", strings.NewReader(body))
		req = req.WithContext(access.With(req.Context(), a))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	admin := &access.Access{TenantID: tenantA, Bypass: true, Perms: []string{"ticketing.settings.manage"}}
	if w := call(admin, http.MethodGet, ""); w.Code != http.StatusForbidden {
		t.Fatalf("tenant admin get = %d, want 403", w.Code)
	}
	if w := call(admin, http.MethodPut, `{"article_cache_seconds":5}`); w.Code != http.StatusForbidden {
		t.Fatalf("tenant admin put = %d, want 403", w.Code)
	}

	owner := &access.Access{TenantID: platformTenant, IsPlatformOwner: true, Bypass: true}
	if w := call(owner, http.MethodPut, `{"article_cache_seconds":5}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"article_cache_seconds":5`) {
		t.Fatalf("owner put = %d %s", w.Code, w.Body)
	}
	if w := call(owner, http.MethodPut, `{"limits":{"vote_per_hour":0}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("owner bad put = %d, want 400", w.Code)
	}
	if w := call(owner, http.MethodGet, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"vote_per_hour":30`) {
		t.Fatalf("owner get = %d %s", w.Code, w.Body)
	}
}
