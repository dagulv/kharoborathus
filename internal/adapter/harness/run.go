// Package harness runs a disposable headless DeepSeek Harness session.
package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	profile "github.com/dagulv/kharoborathus/agents/research"
)

type Runner struct {
	DSH, MCP, API, Key string
	NoTools            bool
}

type output struct{ buf bytes.Buffer } // embedding would promote ReadFrom past the cap

func (o *output) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 65536 {
		return 0, errors.New("oversize harness response")
	}
	return o.buf.Write(p)
}

func (r Runner) Run(ctx context.Context, input []byte) ([]byte, error) { return r.run(ctx, input, "") }
func (r Runner) run(ctx context.Context, input []byte, endpoint string) ([]byte, error) {
	if r.Key == "" || !filepath.IsAbs(r.DSH) || !r.NoTools && (r.API == "" || !filepath.IsAbs(r.MCP)) {
		return nil, errors.New("missing Harness configuration")
	}
	dir, err := os.MkdirTemp("", "kharo-research-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	content := profile.Patch
	if r.NoTools {
		content = profile.SessionPatch
	}
	patch := filepath.Join(dir, "cordis.patch.yml")
	if err = os.WriteFile(patch, content, 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.DSH, "--profile", "headless", "--patch", patch, "--permission-mode", "read-only", "--approval-policy", "never", "-")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DSH_HOME=" + filepath.Join(dir, "dsh"), "DEEPSEEK_API_KEY=" + r.Key}
	if !r.NoTools {
		env, err := r.toolEnv(dir)
		if err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, env...)
	}
	if endpoint != "" {
		cmd.Env = append(cmd.Env, "DEEPSEEK_BASE_URL="+endpoint)
	}
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = 2 * time.Second
	var out output
	cmd.Stdout = &out
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("headless session failed: %w", err)
	}
	return out.buf.Bytes(), nil
}

func (r Runner) toolEnv(dir string) ([]string, error) {
	// Do not forward the model key or any inherited worker secrets to MCP.
	wrapper := filepath.Join(dir, "public-mcp")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec /usr/bin/env -i PATH=\"$PATH\" KHARO_API=\"$KHARO_API\" KHARO_DUCKDB=\"$KHARO_DUCKDB\" '"+strings.ReplaceAll(r.MCP, "'", "'\\''")+"'\n"), 0700); err != nil {
		return nil, fmt.Errorf("err write MCP wrapper: %w", err)
	}
	env := []string{"KHARO_MCP=" + wrapper, "KHARO_API=" + r.API}
	if path := os.Getenv("KHARO_DUCKDB"); path != "" {
		env = append(env, "KHARO_DUCKDB="+path)
	}
	return env, nil
}
