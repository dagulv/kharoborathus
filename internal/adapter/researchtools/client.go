// Package researchtools owns the trusted worker's stdio MCP child.
package researchtools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Client struct {
	window                   time.Time
	calls                    int
	Path, API, Duck, Session string
	Discovery, Cases         bool
	mu                       sync.Mutex
	conn                     *mcp.ClientSession
	allowed                  map[string]bool
}

var unavailable = errors.New("worker tool unavailable")

func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connect(ctx)
}
func (c *Client) connect(ctx context.Context) error {
	if c.conn != nil {
		return nil
	}
	if !filepath.IsAbs(c.Path) || !filepath.IsAbs(c.Duck) || c.Session == "" {
		return unavailable
	}
	cmd := exec.Command(c.Path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "KHARO_WORKER=true", "KHARO_API=" + c.API, "KHARO_DUCKDB=" + c.Duck, "KHARO_ADMIN_SESSION=" + c.Session}
	names := "find_instrument get_entity evaluate_company evaluate_relations list_decisions search_posts search_events get_fundamentals get_prices get_insiders list_discovery get_edge get_private_edge"
	if c.Discovery {
		cmd.Env = append(cmd.Env, "KHARO_DISCOVERY=true")
		names += " queue_discovery get_discovery get_history get_raw_post get_trace get_post"
	}
	if c.Cases {
		cmd.Env = append(cmd.Env, "KHARO_LOCAL_CASES=true")
		names += " start_case get_case case_paths"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "researchd", Version: "1"}, nil)
	conn, e := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if e != nil {
		return e
	}
	found := map[string]bool{}
	for tool, err := range conn.Tools(ctx, nil) {
		if err != nil {
			conn.Close()
			return err
		}
		found[tool.Name] = true
	}
	c.allowed = map[string]bool{}
	for _, name := range strings.Fields(names) {
		if !found[name] {
			conn.Close()
			return unavailable
		}
		c.allowed[name] = true
	}
	c.calls = 0
	c.conn = conn
	return nil
}
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}
func (c *Client) Call(ctx context.Context, name string, in any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	if !c.allowed[name] {
		return nil, unavailable
	}
	// Keep the worker within the per-process MCP limit across phases.
	if c.calls >= 60 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Until(c.window.Add(61 * time.Second))):
		}
		c.calls = 0
	}
	if c.calls == 0 {
		c.window = time.Now()
	}
	c.calls++
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	r, e := c.conn.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
	if e != nil {
		c.conn.Close()
		c.conn = nil
		return nil, unavailable
	}
	if r.IsError || len(r.Content) != 1 {
		return nil, unavailable
	}
	text, ok := r.Content[0].(*mcp.TextContent)
	if !ok || len(text.Text) > 128<<10 {
		return nil, unavailable
	}
	return json.RawMessage(text.Text), nil
}

func (c *Client) checkSession(ctx context.Context) error {
	core, err := coreapi.New(c.API)
	if err != nil {
		return err
	}
	research, err := core.Research(c.Session)
	if err != nil {
		return err
	}
	return research.CheckSession(ctx)
}

// Readiness never starts discovery or a model. An active call owns the connection.
func (c *Client) Ready(ctx context.Context) error {
	if _, e := os.Stat(c.Duck); e != nil {
		return e
	}
	if e := c.checkSession(ctx); e != nil {
		return e
	}
	if !c.mu.TryLock() {
		return nil
	}
	defer c.mu.Unlock()
	if err := c.connect(ctx); err != nil {
		return err
	}
	return c.conn.Ping(ctx, nil)
}
