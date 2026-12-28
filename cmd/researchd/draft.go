package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/dagulv/kharoborathus/internal/adapter/claude"
	"github.com/dagulv/kharoborathus/internal/adapter/harness"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
)

// draftRunner returns the runner and daily launch limit, or nil when drafts are off.
func draftRunner(env func(string) string) (research.Runner, int, error) {
	if env("RESEARCH_DRAFT") != "true" {
		return nil, 0, nil
	}
	limit, err := strconv.Atoi(env("RESEARCH_DAILY_LIMIT"))
	if err != nil || limit <= 0 {
		return nil, 0, errors.New("drafts require a positive RESEARCH_DAILY_LIMIT")
	}
	var runner research.Runner
	var variable, path string
	switch name := env("RESEARCH_RUNNER"); name {
	case "", "harness":
		variable, path = "RESEARCH_DSH", env("RESEARCH_DSH")
		key := env("DEEPSEEK_API_KEY")
		if key == "" {
			return nil, 0, errors.New("harness drafts require DEEPSEEK_API_KEY")
		}
		runner = harness.Runner{DSH: path, Key: key, NoTools: true}
	case "claude":
		if env("RESEARCH_ENV") == "production" {
			return nil, 0, errors.New("the claude runner is refused in production")
		}
		variable, path = "RESEARCH_CLAUDE", env("RESEARCH_CLAUDE")
		runner = claude.Runner{Path: path}
	default:
		return nil, 0, fmt.Errorf("unknown RESEARCH_RUNNER %q", name)
	}
	if !filepath.IsAbs(path) {
		return nil, 0, fmt.Errorf("%s must be an absolute path", variable)
	}
	if _, err := exec.LookPath(path); err != nil {
		return nil, 0, fmt.Errorf("err find %s: %w", variable, err)
	}
	return runner, limit, nil
}
