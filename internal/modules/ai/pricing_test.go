package ai

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/ticketing-service/internal/modules/tickets"
)

// fakePrices answers registry prices by output key and counts the reads.
type fakePrices struct {
	mu     sync.Mutex
	prices map[string]int64
	err    error
	reads  map[string]int
}

func newFakePrices(p map[string]int64) *fakePrices {
	return &fakePrices{prices: p, reads: map[string]int{}}
}

func (f *fakePrices) OutputCredits(_ context.Context, _ uuid.UUID, output string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[output]++
	if f.err != nil {
		return 0, f.err
	}
	p, ok := f.prices[output]
	if !ok {
		return 0, errors.New("unknown output")
	}
	return p, nil
}

func pricedRig(balance int64, src PriceSource) *rig {
	r := newRig(balance, false)
	r.svc.prices = newPrices(src, zap.NewNop())
	return r
}

// The wallet is checked and charged the registry price of the feature, not a fixed one.
func TestMeteredChargesRegistryPrice(t *testing.T) {
	src := newFakePrices(map[string]int64{"ticketing_summary": 3, "ticketing_reply": 2})
	r := pricedRig(10, src)
	r.model.answer = "The printer jams on every job."
	tk := r.tickets.add(uuid.New(), tickets.StatusOpen)

	out, err := r.svc.Summarize(context.Background(), tk, "summary-key-01")
	if err != nil {
		t.Fatal(err)
	}
	if out.Credits.Charged != 3 {
		t.Fatalf("charged = %d, want the registry price 3", out.Credits.Charged)
	}
	if bal, _, _ := r.wallet.state(); bal != 7 {
		t.Fatalf("balance = %d, want 7", bal)
	}
	if src.reads["ticketing_summary"] != 1 {
		t.Fatalf("price reads = %v", src.reads)
	}
}

// A price is read once per cache period per feature.
func TestPricesAreCached(t *testing.T) {
	src := newFakePrices(map[string]int64{"ticketing_summary": 2})
	p := newPrices(src, zap.NewNop())
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	tenant := uuid.New()

	for range 3 {
		if c := p.credits(context.Background(), tenant, FeatureSummary); c != 2 {
			t.Fatalf("credits = %d", c)
		}
	}
	if src.reads["ticketing_summary"] != 1 {
		t.Fatalf("reads = %d, want 1 within the cache period", src.reads["ticketing_summary"])
	}
	src.prices["ticketing_summary"] = 4
	now = now.Add(priceTTL)
	if c := p.credits(context.Background(), tenant, FeatureSummary); c != 4 {
		t.Fatalf("after the cache period credits = %d, want the new price 4", c)
	}
}

// An unreachable registry, an output it does not know and a price below one credit all cost the
// fallback, and the registry is asked again after the short fallback period.
func TestPricesFallBack(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	tenant := uuid.New()

	down := newFakePrices(nil)
	down.err = errors.New("connection refused")
	p := newPrices(down, zap.NewNop())
	p.now = func() time.Time { return now }
	if c := p.credits(context.Background(), tenant, FeatureReply); c != fallbackCredits {
		t.Fatalf("unreachable: %d", c)
	}
	p.credits(context.Background(), tenant, FeatureReply)
	if down.reads["ticketing_reply"] != 1 {
		t.Fatalf("reads within the fallback period = %d, want 1", down.reads["ticketing_reply"])
	}
	now = now.Add(fallbackTTL)
	p.credits(context.Background(), tenant, FeatureReply)
	if down.reads["ticketing_reply"] != 2 {
		t.Fatalf("reads after the fallback period = %d, want 2", down.reads["ticketing_reply"])
	}

	unknown := newPrices(newFakePrices(map[string]int64{}), zap.NewNop())
	if c := unknown.credits(context.Background(), tenant, FeatureKBDraft); c != fallbackCredits {
		t.Fatalf("unknown output: %d", c)
	}
	zero := newPrices(newFakePrices(map[string]int64{"ticketing_classify": 0}), zap.NewNop())
	if c := zero.credits(context.Background(), tenant, FeatureClassify); c != fallbackCredits {
		t.Fatalf("zero price: %d", c)
	}
	if c := newPrices(nil, zap.NewNop()).credits(context.Background(), tenant, FeatureClassify); c != fallbackCredits {
		t.Fatalf("no source: %d", c)
	}
}

func TestOutputKey(t *testing.T) {
	if got := OutputKey(FeatureAutoClassify); got != "ticketing_auto_classify" {
		t.Fatalf("OutputKey = %q", got)
	}
}
