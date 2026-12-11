package service

import (
	"context"
	"crypto/sha256"
	"fmt"
)

// CatalogRevision is admin-only. No API keys, account settings or user rates
// are sent to the consumer. Display clients receive a separate opaque version.
type CatalogRevision struct {
	Groups   map[int64]CatalogGroupRevision `json:"groups"`
	Channels string                         `json:"channels"`
	Prices   string                         `json:"prices"`
}

type CatalogGroupRevision struct {
	Revision string  `json:"revision"`
	Name     string  `json:"name"`
	Platform string  `json:"platform"`
	Rate     float64 `json:"rate_multiplier"`
}

func (s *ChannelService) CatalogRevision(ctx context.Context) (*CatalogRevision, error) {
	reader, ok := s.repo.(interface {
		CatalogRevision(context.Context) (*CatalogRevision, error)
	})
	if !ok {
		return nil, fmt.Errorf("catalog revisions unavailable")
	}
	revision, err := reader.CatalogRevision(ctx)
	if err != nil {
		return nil, err
	}
	if s.pricingService == nil {
		return nil, fmt.Errorf("pricing service unavailable")
	}
	p := s.pricingService
	p.mu.RLock()
	revision.Prices = fmt.Sprintf("%x", sha256.Sum256([]byte(p.localHash+"\x00"+p.customFilesHash)))
	p.mu.RUnlock()
	return revision, nil
}
