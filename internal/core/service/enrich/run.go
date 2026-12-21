package enrich

import (
	"context"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	work "github.com/dagulv/kharoborathus/internal/core/service/article"
)

func (s *Service) worker() work.Worker {
	return work.Worker{Store: s.RawPosts, Status: domain.StatusAccepted, Process: s.Enrich}
}

func (s *Service) Run(ctx context.Context, l *slog.Logger) error {
	return s.worker().Run(ctx, l, s.LLM.Schedule(), 5)
}
