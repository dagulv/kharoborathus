package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
)

type registryImporter interface {
	ImportRegistry(context.Context, []byte) error
}

// Returns nothing: a bad registry file must not stop Core.
func importRegistry(ctx context.Context, s registryImporter, file string, l *slog.Logger) {
	if file == "" {
		return
	}

	data, err := os.ReadFile(file)
	if err != nil {
		l.Error("research registry not imported", "err", fmt.Errorf("err read registry: %w", err))
		return
	}

	if err := s.ImportRegistry(ctx, data); err != nil {
		l.Error("research registry not imported", "err", fmt.Errorf("err import registry: %w", err))
	}
}
