package enrich

import (
	"context"
	"log/slog"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	work "github.com/dagulv/kharoborathus/internal/core/service/article"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
)

func (s *Service) worker() work.Worker {
	return work.Worker{Store: s.RawPosts, Status: domain.StatusAccepted, Process: s.Enrich, Claim: func(ctx context.Context, status string) (domain.RawPost, bool, error) {
		if !s.LLM.Schedule().Active(time.Now()) {
			return s.RawPosts.ClaimUrgent(ctx, urgencyMaxAge, urgencyThreshold, peakCap)
		}
		return s.RawPosts.ClaimWork(ctx, status)
	}}
}

func (s *Service) Run(ctx context.Context, l *slog.Logger) error {
	return s.worker().Run(ctx, l, schedule.Always, 5)
}
