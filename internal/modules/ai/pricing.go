package ai

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// AI prices are platform configuration kept in one place: marketflow-ai's output registry, which
// prices every AI output in credits and which the platform owner overrides through the marketflow
// platform provider setting ai_registry/outputs. Ticketing never holds a price of its own. Each
// feature is the registry output named by OutputKey, read through PriceSource and kept for
// priceTTL. When the registry cannot be read, or has no usable price for the output, the call
// costs fallbackCredits and the reason is logged.

// PriceSource reads the credit price of one registry output (clients.CreditPriceClient).
type PriceSource interface {
	OutputCredits(ctx context.Context, tenantID uuid.UUID, output string) (int64, error)
}

// OutputKey is the marketflow-ai registry output that prices a ticketing feature, for example
// ticketing_summary. This is the single mapping from a ticketing feature to its central price.
func OutputKey(f Feature) string { return "ticketing_" + string(f) }

const (
	// fallbackCredits is what a call costs while its central price cannot be read.
	fallbackCredits int64 = 1
	// priceTTL is how long a read price is kept in this replica.
	priceTTL = 5 * time.Minute
	// fallbackTTL is how long a fallback is kept before the registry is asked again, so an
	// unreachable registry costs one attempt (and one log line) a minute per feature.
	fallbackTTL = time.Minute
)

type priceEntry struct {
	credits int64
	until   time.Time
}

// prices caches the per-feature credit price read from the central registry.
type prices struct {
	src PriceSource
	log *zap.Logger
	now func() time.Time

	mu    sync.Mutex
	cache map[Feature]priceEntry
}

func newPrices(src PriceSource, log *zap.Logger) *prices {
	if src == nil {
		log.Warn("no AI price source wired; every AI call costs the fallback price",
			zap.Int64("credits", fallbackCredits))
	}
	return &prices{src: src, log: log, now: time.Now, cache: map[Feature]priceEntry{}}
}

// credits is the price of one call of the feature. It never fails: a price that cannot be read is
// fallbackCredits, logged.
func (p *prices) credits(ctx context.Context, tenantID uuid.UUID, f Feature) int64 {
	if p == nil || p.src == nil {
		return fallbackCredits
	}
	now := p.now()
	p.mu.Lock()
	if e, ok := p.cache[f]; ok && now.Before(e.until) {
		p.mu.Unlock()
		return e.credits
	}
	p.mu.Unlock()

	c, err := p.src.OutputCredits(ctx, tenantID, OutputKey(f))
	entry := priceEntry{credits: c, until: now.Add(priceTTL)}
	switch {
	case err != nil:
		p.log.Warn("AI price not read from the central registry, using the fallback",
			zap.String("feature", string(f)), zap.String("output", OutputKey(f)),
			zap.Int64("credits", fallbackCredits), zap.Error(err))
		entry = priceEntry{credits: fallbackCredits, until: now.Add(fallbackTTL)}
	case c < 1:
		p.log.Warn("central AI price is not a positive number of credits, using the fallback",
			zap.String("feature", string(f)), zap.String("output", OutputKey(f)),
			zap.Int64("price", c), zap.Int64("credits", fallbackCredits))
		entry = priceEntry{credits: fallbackCredits, until: now.Add(fallbackTTL)}
	}
	p.mu.Lock()
	p.cache[f] = entry
	p.mu.Unlock()
	return entry.credits
}
