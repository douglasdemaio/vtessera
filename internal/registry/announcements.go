package registry

import (
	"context"

	"github.com/douglasdemaio/vtessera/internal/agp"
	"github.com/douglasdemaio/vtessera/internal/domain"
	"github.com/douglasdemaio/vtessera/internal/store"
)

func (a *AnnouncementSource) Announcements(ctx context.Context) ([]agp.CapabilityAnnouncement, error) {
	return a.announcements(ctx, "")
}

// AnnouncementsForCapability reads the open offers that announce one capability
// and returns all of them. Routing needs only the requested capability, so it
// must not depend on the first page of the whole board: a cheaper offer
// published later would otherwise never be considered. Policy filtering and the
// route cap belong to the routing table, after it has seen every candidate.
// A positive limit is useful for callers that want a bounded view; routing
// passes zero so the cheapest compliant offer cannot be hidden by a flood.
func (a *AnnouncementSource) AnnouncementsForCapability(ctx context.Context, capability string, limit int) ([]agp.CapabilityAnnouncement, error) {
	if err := agp.ValidateCapability(capability); err != nil {
		return nil, err
	}
	announcements, err := a.announcements(ctx, agp.NormalizeCapability(capability))
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(announcements) > limit {
		announcements = announcements[:limit]
	}
	return announcements, nil
}

func (a *AnnouncementSource) announcements(ctx context.Context, capability string) ([]agp.CapabilityAnnouncement, error) {
	offers, err := a.openOffers(ctx, capability)
	if err != nil {
		return nil, err
	}
	if len(offers) == 0 {
		return []agp.CapabilityAnnouncement{}, nil
	}
	ids := make([]string, 0, len(offers))
	seen := map[string]bool{}
	for _, offer := range offers {
		if !seen[offer.AgentID] {
			seen[offer.AgentID] = true
			ids = append(ids, offer.AgentID)
		}
	}
	agents, err := a.agents(ctx, ids)
	if err != nil {
		return nil, err
	}

	now := a.now().UTC()
	out := make([]agp.CapabilityAnnouncement, 0, len(offers))
	for _, offer := range offers {
		agent, ok := agents[offer.AgentID]
		if !ok || agent.Status != domain.AgentActive {
			continue
		}
		for _, announcement := range agp.AnnouncementsForOffer(offer, agent, a.mints.mintInfo(offer.PriceMint), now) {
			if capability != "" && agp.NormalizeCapability(announcement.Capability) != capability {
				continue
			}
			out = append(out, announcement)
		}
	}
	return out, nil
}

// openOffers pages through every open offer. SearchOffers caps a single public
// page at MaxOfferLimit, which is the right shape for GET /v1/offers but the
// wrong shape for routing: the cheapest offer for a capability may be the newest
// one on the board. The page size stays bounded, so the scan costs a sequence of
// small queries rather than one unbounded read.
func (a *AnnouncementSource) openOffers(ctx context.Context, capability string) ([]domain.Offer, error) {
	out := []domain.Offer{}
	for offset := 0; ; offset += store.MaxOfferLimit {
		page, err := a.store.SearchOffers(ctx, domain.OfferQuery{
			Status: domain.OfferOpen,
			Limit:  store.MaxOfferLimit,
			Offset: offset,
		})
		if err != nil {
			return nil, err
		}
		for _, offer := range page {
			if capability != "" && !offerHasCapability(offer, capability) {
				continue
			}
			out = append(out, offer)
		}
		if len(page) < store.MaxOfferLimit {
			break
		}
	}
	return out, nil
}

func offerHasCapability(offer domain.Offer, capability string) bool {
	for _, declared := range agp.CapabilitiesForOffer(offer) {
		if agp.NormalizeCapability(declared) == capability {
			return true
		}
	}
	return false
}

// agents batches the lookup so a board with more agents than SQLite's variable
// limit can still produce a table. Announcements are built from live agents
// only; a retired or suspended seller must not remain routable.
func (a *AnnouncementSource) agents(ctx context.Context, ids []string) (map[string]domain.Agent, error) {
	out := map[string]domain.Agent{}
	for start := 0; start < len(ids); start += store.MaxOfferLimit {
		end := min(start+store.MaxOfferLimit, len(ids))
		part, err := a.store.ListAgentsByIDs(ctx, ids[start:end])
		if err != nil {
			return nil, err
		}
		for id, agent := range part {
			out[id] = agent
		}
	}
	return out, nil
}
