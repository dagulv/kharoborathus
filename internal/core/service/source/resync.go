package source

import (
	"context"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

// Resync commits the new revision before the admin receives a confirmation.
func (s *Service) Resync(ctx context.Context, id string, override bool) (bool, error) {
	p, ok, err := s.RawPostStore.Reclaim(ctx, id, override)
	if ok {
		s.step(ctx, p.ID, domain.StepResync, domain.OutcomePassed, "", map[string]any{"override": override}, nil)
	}
	return ok, err
}
