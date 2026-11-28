package tickets

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeCSATSettings answers one tenant's survey settings, or an error.
type fakeCSATSettings struct {
	enabled bool
	ttl     time.Duration
	err     error
	asked   []uuid.UUID
}

func (f *fakeCSATSettings) CSATPolicy(_ context.Context, tenantID uuid.UUID) (bool, time.Duration, error) {
	f.asked = append(f.asked, tenantID)
	return f.enabled, f.ttl, f.err
}

const testSurveyURL = "https://ticketing.example/support/csat"

// A tenant that turned surveys off gets no token and no event on resolve.
func TestCSATTenantTurnedSurveysOff(t *testing.T) {
	svc, repo, out := newCSATFixture(t, "jane@example.com")
	settings := &fakeCSATSettings{enabled: false, ttl: 7 * 24 * time.Hour}
	svc.SetCSAT(CSATConfig{SurveyURL: testSurveyURL, Settings: settings})

	if err := svc.csatTx(context.Background(), repo, out, repo.ticket, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(out.Events) != 0 {
		t.Fatalf("events = %d, want none while surveys are off", len(out.Events))
	}
	if _, ok := readCSATState(repo.ticket.Metadata); ok {
		t.Fatal("a token was stored while surveys are off")
	}
	if len(settings.asked) != 1 || settings.asked[0] != repo.ticket.TenantID {
		t.Fatalf("settings asked for %v, want the ticket's tenant", settings.asked)
	}
}

// The link works for the tenant's own validity, in the stored expiry and the event.
func TestCSATLinkUsesTenantValidity(t *testing.T) {
	svc, repo, out := newCSATFixture(t, "jane@example.com")
	svc.SetCSAT(CSATConfig{SurveyURL: testSurveyURL, Settings: &fakeCSATSettings{enabled: true, ttl: 3 * 24 * time.Hour}})
	resolved := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	issue(t, svc, repo, out, resolved)

	want := resolved.Add(3 * 24 * time.Hour)
	st, _ := readCSATState(repo.ticket.Metadata)
	if !st.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at = %v, want %v", st.ExpiresAt, want)
	}
	if got := out.Events[0].Data["csat_expires_at"]; got != want.Format(time.RFC3339) {
		t.Fatalf("csat_expires_at = %v, want %s", got, want.Format(time.RFC3339))
	}
}

// Settings that cannot be read never fail the resolve: the survey goes out with the defaults.
func TestCSATSettingsUnreadableUsesDefaults(t *testing.T) {
	svc, repo, out := newCSATFixture(t, "jane@example.com")
	svc.SetCSAT(CSATConfig{SurveyURL: testSurveyURL, Settings: &fakeCSATSettings{err: errors.New("database down")}})
	resolved := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	issue(t, svc, repo, out, resolved)

	st, _ := readCSATState(repo.ticket.Metadata)
	if want := resolved.Add(DefaultCSATTokenTTL); !st.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at = %v, want the default %v", st.ExpiresAt, want)
	}
}
