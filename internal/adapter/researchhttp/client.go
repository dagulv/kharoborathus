package researchhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Client struct{ Base, Token string }
type Target struct {
	ID       string `json:"id"`
	Cursor   int    `json:"cursor,omitempty"`
	Artifact string `json:"artifact,omitempty"`
}

func (c Client) Call(ctx context.Context, op string, t Target, in *rs.Request) (json.RawMessage, error) {
	u, e := url.Parse(c.Base)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(c.Token) < 32 || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
		return nil, rs.Invalid
	}
	endpoint := strings.TrimSuffix(c.Base, "/") + root
	method := "GET"
	var b []byte
	if op == "submit" {
		if in == nil {
			return nil, rs.Invalid
		}
		method = "POST"
		b, e = json.Marshal(in)
		if e != nil {
			return nil, e
		}
	} else {
		if len(t.ID) != 36 || uuid.Validate(t.ID) != nil {
			return nil, rs.Invalid
		}
		endpoint += "/" + t.ID
		switch op {
		case "status":
		case "cancel", "resume":
			method = "POST"
			endpoint += "/" + op
		case "result":
			endpoint += "/result?cursor=" + strconv.Itoa(t.Cursor)
		case "artifact":
			if !regexp.MustCompile("^[a-z0-9-]+$").MatchString(t.Artifact) {
				return nil, rs.Invalid
			}
			endpoint += "/artifacts/" + t.Artifact + "?cursor=" + strconv.Itoa(t.Cursor)
		default:
			return nil, rs.Invalid
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(b))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	cli := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := cli.Do(req)
	if e != nil {
		return nil, errors.New("research server unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 202 {
		return nil, errors.New(res.Status)
	}
	data, e := io.ReadAll(io.LimitReader(res.Body, 1+128<<10))
	if e != nil || len(data) > 128<<10 || !json.Valid(data) {
		return nil, errors.New("invalid or oversized response")
	}
	return data, nil
}
func reply(b json.RawMessage, e error) (*mcp.CallToolResult, any, error) {
	if e != nil {
		return nil, nil, e
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}
func (c Client) MCP() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "research-jobs", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "submit_research", Description: "Submit one profiled company. Discovery and draft can incur provider charges. Explicitly select each capability."}, func(ctx context.Context, _ *mcp.CallToolRequest, in rs.Request) (*mcp.CallToolResult, any, error) {
		return reply(c.Call(ctx, "submit", Target{}, &in))
	})
	for name, op := range map[string]string{"get_research": "status", "get_research_result": "result", "read_research_artifact": "artifact", "cancel_research": "cancel", "resume_research": "resume"} {
		mcp.AddTool(s, &mcp.Tool{Name: name, Description: "Private research session " + op + ". Use session id. For artifacts supply artifact id and byte cursor."}, func(ctx context.Context, _ *mcp.CallToolRequest, t Target) (*mcp.CallToolResult, any, error) {
			return reply(c.Call(ctx, op, t, nil))
		})
	}
	return s
}
