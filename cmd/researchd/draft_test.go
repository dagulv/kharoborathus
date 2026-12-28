package main

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/claude"
	"github.com/dagulv/kharoborathus/internal/adapter/harness"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
)

func TestDraftRunner(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "runner")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// Resolves to the executable, so only an absolute path check rejects it.
	relative, err := filepath.Rel(wd, exe)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}

	local := map[string]string{"RESEARCH_RUNNER": "claude", "RESEARCH_DRAFT": "true", "RESEARCH_CLAUDE": exe, "RESEARCH_DAILY_LIMIT": "1"}
	dsh := map[string]string{"RESEARCH_ENV": "development", "RESEARCH_DRAFT": "true", "RESEARCH_DSH": exe, "RESEARCH_DAILY_LIMIT": "1", "DEEPSEEK_API_KEY": "mock"}
	with := func(base map[string]string, key, value string) map[string]string {
		env := maps.Clone(base)
		env[key] = value
		return env
	}

	for _, tc := range []struct {
		name   string
		env    map[string]string
		runner research.Runner
		limit  int
		fails  bool
	}{
		{name: "draft off", env: with(local, "RESEARCH_DRAFT", "1")},
		{name: "claude", env: local, runner: claude.Runner{Path: exe}, limit: 1},
		{name: "claude in production", env: with(local, "RESEARCH_ENV", "production"), fails: true},
		{name: "claude relative path", env: with(local, "RESEARCH_CLAUDE", relative), fails: true},
		{name: "claude missing file", env: with(local, "RESEARCH_CLAUDE", missing), fails: true},
		{name: "claude not executable", env: with(local, "RESEARCH_CLAUDE", plain), fails: true},
		{name: "claude no limit", env: with(local, "RESEARCH_DAILY_LIMIT", ""), fails: true},
		{name: "unknown runner", env: with(dsh, "RESEARCH_RUNNER", "other"), fails: true},
		{name: "harness", env: dsh, runner: harness.Runner{DSH: exe, Key: "mock", NoTools: true}, limit: 1},
		{name: "harness in production", env: with(dsh, "RESEARCH_ENV", "production"), runner: harness.Runner{DSH: exe, Key: "mock", NoTools: true}, limit: 1},
		{name: "harness no key", env: with(dsh, "DEEPSEEK_API_KEY", ""), fails: true},
		{name: "harness no limit", env: with(dsh, "RESEARCH_DAILY_LIMIT", ""), fails: true},
		{name: "harness limit 0", env: with(dsh, "RESEARCH_DAILY_LIMIT", "0"), fails: true},
		{name: "harness relative path", env: with(dsh, "RESEARCH_DSH", relative), fails: true},
		{name: "harness missing file", env: with(dsh, "RESEARCH_DSH", missing), fails: true},
		{name: "harness not executable", env: with(dsh, "RESEARCH_DSH", plain), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, limit, err := draftRunner(func(key string) string { return tc.env[key] })
			if tc.fails {
				if err == nil {
					t.Fatalf("got %#v, limit %d; want an error", runner, limit)
				}
				return
			}
			if err != nil || runner != tc.runner || limit != tc.limit {
				t.Fatalf("got %#v, limit %d, error %v; want %#v, limit %d", runner, limit, err, tc.runner, tc.limit)
			}
		})
	}
}
