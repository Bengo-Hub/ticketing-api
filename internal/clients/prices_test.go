package clients

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The price is read from marketflow-ai's forecast route with the service key; an output the
// registry does not know is an error, so the caller falls back.
func TestCreditPriceClient(t *testing.T) {
	tenant := uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/internal/credits/forecast" || r.Header.Get("X-API-Key") != "k" {
			t.Errorf("request = %s %s key=%q", r.Method, r.URL.Path, r.Header.Get("X-API-Key"))
		}
		var body struct {
			TenantID string `json:"tenant_id"`
			Output   string `json:"output"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.TenantID != tenant.String() {
			t.Errorf("tenant_id = %q", body.TenantID)
		}
		if body.Output != "ticketing_summary" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unknown output"}`))
			return
		}
		_, _ = w.Write([]byte(`{"count":1,"credits_each":3,"credits_needed":3,"balance":-1,"enough":true}`))
	}))
	defer srv.Close()

	c := NewCreditPriceClient(srv.URL, "k", zap.NewNop())
	got, err := c.OutputCredits(context.Background(), tenant, "ticketing_summary")
	if err != nil || got != 3 {
		t.Fatalf("price = %d, %v", got, err)
	}
	if _, err := c.OutputCredits(context.Background(), tenant, "ticketing_unknown"); err == nil {
		t.Fatal("an unknown output did not return an error")
	}
	if _, err := NewCreditPriceClient(srv.URL, "", zap.NewNop()).OutputCredits(context.Background(), tenant, "ticketing_summary"); err == nil {
		t.Fatal("a missing service key did not return an error")
	}
}
