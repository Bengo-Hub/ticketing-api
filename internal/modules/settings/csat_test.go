package settings

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/platform/access"
)

func csatRequest(method, body string) *http.Request {
	r := httptest.NewRequest(method, "/acme/settings/csat", strings.NewReader(body))
	return r.WithContext(access.With(r.Context(), &access.Access{TenantID: tenantA, TenantSlug: "acme"}))
}

func decodeCSAT(t *testing.T, w *httptest.ResponseRecorder) CSATSettings {
	t.Helper()
	var c CSATSettings
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return c
}

// Surveys are on with a 7 day link until the tenant changes them; a field left out keeps its value.
func TestCSATSettingsDefaultsAndPartialSave(t *testing.T) {
	svc := NewService(newMemStore())
	h := NewHandler(svc, nil, zap.NewNop())

	w := httptest.NewRecorder()
	h.GetCSAT(w, csatRequest(http.MethodGet, ""))
	if got := decodeCSAT(t, w); w.Code != http.StatusOK || !got.Enabled || got.LinkValidDays != DefaultCSATLinkDays {
		t.Fatalf("defaults = %d %+v", w.Code, got)
	}
	on, ttl, err := svc.CSATPolicy(context.Background(), tenantA)
	if err != nil || !on || ttl != 7*24*time.Hour {
		t.Fatalf("default policy = %v %v %v", on, ttl, err)
	}

	w = httptest.NewRecorder()
	h.PutCSAT(w, csatRequest(http.MethodPut, `{"link_valid_days":14}`))
	if got := decodeCSAT(t, w); w.Code != http.StatusOK || !got.Enabled || got.LinkValidDays != 14 {
		t.Fatalf("after days = %d %+v", w.Code, got)
	}

	w = httptest.NewRecorder()
	h.PutCSAT(w, csatRequest(http.MethodPut, `{"enabled":false}`))
	if got := decodeCSAT(t, w); w.Code != http.StatusOK || got.Enabled || got.LinkValidDays != 14 {
		t.Fatalf("after off = %d %+v", w.Code, got)
	}
	on, ttl, _ = svc.CSATPolicy(context.Background(), tenantA)
	if on || ttl != 14*24*time.Hour {
		t.Fatalf("policy = %v %v", on, ttl)
	}
}

// A validity outside 1 to 30 days is refused and nothing is saved.
func TestCSATSettingsBounds(t *testing.T) {
	svc := NewService(newMemStore())
	h := NewHandler(svc, nil, zap.NewNop())
	for _, body := range []string{`{"link_valid_days":0}`, `{"link_valid_days":31}`, `{"enabled":false,"link_valid_days":-2}`} {
		w := httptest.NewRecorder()
		h.PutCSAT(w, csatRequest(http.MethodPut, body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, w.Code)
		}
	}
	if c, _ := svc.CSAT(context.Background(), tenantA); !c.Enabled || c.LinkValidDays != DefaultCSATLinkDays {
		t.Fatalf("a refused save changed the settings: %+v", c)
	}
	for _, days := range []int{MinCSATLinkDays, MaxCSATLinkDays} {
		if err := svc.SetCSAT(context.Background(), tenantA, nil, &days); err != nil {
			t.Fatalf("days %d: %v", days, err)
		}
	}
}

// A stored validity outside the bounds (written by hand) is clamped on read.
func TestCSATSettingsClampsStoredValue(t *testing.T) {
	store := newMemStore()
	store.doc[SectionCSAT] = map[string]any{keyCSATLinkDays: 365}
	svc := NewService(store)
	if c, err := svc.CSAT(context.Background(), tenantA); err != nil || c.LinkValidDays != MaxCSATLinkDays {
		t.Fatalf("clamped = %+v %v", c, err)
	}
}

// Saving the csat section leaves the other sections alone.
func TestCSATSettingsKeepOtherSections(t *testing.T) {
	svc := NewService(newMemStore())
	if err := svc.SetAI(context.Background(), tenantA, AISettings{AutoClassify: true}); err != nil {
		t.Fatal(err)
	}
	off := false
	if err := svc.SetCSAT(context.Background(), tenantA, &off, nil); err != nil {
		t.Fatal(err)
	}
	if on, _ := svc.AutoClassify(context.Background(), tenantA); !on {
		t.Fatal("saving csat settings changed the ai section")
	}
}
