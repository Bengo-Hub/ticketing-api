package clients

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// CreditPriceClient reads AI credit prices from marketflow-ai's output registry, the platform's one
// place for AI prices (marketflow-ai internal/registry; the platform owner overrides it through
// the marketflow platform provider setting ai_registry/outputs). It uses the S2S forecast route
// marketflow-api already calls:
//
//	POST /api/v1/internal/credits/forecast {tenant_id, output}  ->  {credits_each, ...}
//
// Nothing is spent. An output the registry does not know answers 400, which is returned as an
// error so the caller falls back and logs it.
type CreditPriceClient struct {
	apiKey string
	client *serviceclient.Client
}

// NewCreditPriceClient creates the client. apiKey is the shared INTERNAL_SERVICE_KEY. A price read
// is small and cached by the caller, so it gets a short timeout of its own.
func NewCreditPriceClient(baseURL, apiKey string, logger *zap.Logger) *CreditPriceClient {
	cfg := serviceclient.DefaultConfig(strings.TrimSuffix(baseURL, "/"), "marketflow-ai", logger.Named("credit-price-client"))
	cfg.Timeout = 3 * time.Second
	cfg.MaxElapsedTime = 5 * time.Second
	return &CreditPriceClient{apiKey: apiKey, client: serviceclient.New(cfg)}
}

type forecastResponse struct {
	CreditsEach int64 `json:"credits_each"`
}

// OutputCredits is the price of one unit of the registry output, in credits.
func (c *CreditPriceClient) OutputCredits(ctx context.Context, tenantID uuid.UUID, output string) (int64, error) {
	if c.apiKey == "" {
		return 0, errors.New("prices: INTERNAL_SERVICE_KEY is not configured")
	}
	body := map[string]any{"tenant_id": tenantID.String(), "output": output}
	resp, err := c.client.Post(ctx, "/api/v1/internal/credits/forecast", body,
		map[string]string{"X-API-Key": c.apiKey, "X-Tenant-ID": tenantID.String()})
	if err != nil {
		return 0, fmt.Errorf("prices: forecast %s: %w", output, err)
	}
	if !resp.IsSuccess() {
		return 0, fmt.Errorf("prices: forecast %s: status %d", output, resp.StatusCode)
	}
	var out forecastResponse
	if err := resp.DecodeJSON(&out); err != nil {
		return 0, fmt.Errorf("prices: forecast %s decode: %w", output, err)
	}
	return out.CreditsEach, nil
}
