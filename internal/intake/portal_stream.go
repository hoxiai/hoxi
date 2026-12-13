package intake

// SubscribePortal registers a bounded stream. A revoked or closed link returns
// a closed channel, including when revocation raced the initial HTTP check.
func (s *Service) SubscribePortal(linkID string) (<-chan SanitizedStreamEvent, func()) {
	ch := make(chan SanitizedStreamEvent, 32)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.activeLinkLocked(linkID); !ok {
		close(ch)
		return ch, func() {}
	}
	if s.portalSubs[linkID] == nil {
		s.portalSubs[linkID] = make(map[chan SanitizedStreamEvent]struct{})
	}
	s.portalSubs[linkID][ch] = struct{}{}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		set := s.portalSubs[linkID]
		delete(set, ch)
		if len(set) == 0 {
			delete(s.portalSubs, linkID)
		}
	}
}

// Send and close share the lock. No blocking send or HTTP write runs under it.
func (s *Service) closePortalStreamsLocked(linkID string) {
	for ch := range s.portalSubs[linkID] {
		close(ch)
		for range ch { // discard buffered notifications on revocation
		}
	}
	delete(s.portalSubs, linkID)
}

func (s *Service) broadcastPortal(linkID string, evt SanitizedStreamEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.activeLinkLocked(linkID); !ok {
		// Expired links still exist. For a pending deletion, DeleteLink owns
		// closure after persistence and may yet restore the grant on failure.
		if _, exists := s.links[linkID]; exists {
			s.closePortalStreamsLocked(linkID)
		}
		return
	}
	for ch := range s.portalSubs[linkID] {
		select {
		case ch <- evt:
		default:
		}
	}
}
