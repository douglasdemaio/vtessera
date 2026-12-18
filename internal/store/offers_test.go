package store

import (
	"context"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/domain"
)

func TestOfferExpiryCloseDoesNotRewriteFreshOrClosedOffers(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.CreateAgent(ctx, testAgent("alice")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	expired := testOffer("expired", "alice")
	expired.ExpiresAt = now.Add(-time.Minute)
	fresh := testOffer("fresh", "alice")
	fresh.ExpiresAt = now.Add(time.Minute)
	closed := testOffer("closed", "alice")
	closed.Status = domain.OfferClosed
	closed.UpdatedAt = now.Add(-2 * time.Minute)
	closed.ExpiresAt = now.Add(-time.Minute)
	withoutDeadline := testOffer("without-deadline", "alice")
	for _, offer := range []domain.Offer{expired, fresh, closed, withoutDeadline} {
		if err := s.CreateOffer(ctx, offer, ""); err != nil {
			t.Fatal(err)
		}
	}

	changed, err := s.CloseExpiredOffer(ctx, expired.ID, now, now)
	if err != nil || !changed {
		t.Fatalf("expired close = %v, %v, want closed", changed, err)
	}
	for _, tc := range []struct {
		name string
		id   string
	}{
		{name: "already expired by sweep", id: expired.ID},
		{name: "deadline still ahead", id: fresh.ID},
		{name: "closed by seller", id: closed.ID},
		{name: "no deadline", id: withoutDeadline.ID},
		{name: "missing", id: "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, err := s.CloseExpiredOffer(ctx, tc.id, now, now)
			if err != nil || changed {
				t.Fatalf("CloseExpiredOffer = %v, %v, want unchanged without error", changed, err)
			}
		})
	}

	gotExpired, err := s.GetOffer(ctx, expired.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotExpired.Status != domain.OfferClosed || !gotExpired.UpdatedAt.Equal(now) {
		t.Errorf("expired offer = status %s, updatedAt %s; want closed at %s", gotExpired.Status, gotExpired.UpdatedAt, now)
	}
	gotClosed, err := s.GetOffer(ctx, closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotClosed.UpdatedAt.Equal(closed.UpdatedAt) {
		t.Errorf("seller close time = %s, want original %s", gotClosed.UpdatedAt, closed.UpdatedAt)
	}
}
