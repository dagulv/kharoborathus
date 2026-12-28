package coreapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Research struct {
	Client
	session string
}

func (c Client) Research(session string) (Research, error) {
	u, err := url.Parse(c.base)
	if err != nil {
		return Research{}, err
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	cookie := http.Cookie{Name: "session", Value: session}
	if session != "" && ((!local && u.Scheme != "https") || cookie.Valid() != nil) {
		return Research{}, errors.New("admin session requires HTTPS or loopback and a valid cookie value")
	}
	return Research{c, session}, nil
}

// CheckSession fails only when Core rejects the session. A Core that is down or slow says nothing about it.
func (c Research) CheckSession(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/admin/categories", nil)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: c.session})
	res, err := noRedirect.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return errors.New("Core rejects the admin session")
	}
	return nil
}

// Call accepts operation names, never URLs. Public calls never carry a session.
func (c Research) Call(ctx context.Context, op, id string, q url.Values, body any, idem string) (json.RawMessage, error) {
	method := "GET"
	var path string
	switch op {
	case "search_posts", "search_events", "search_entities", "list_changes":
		path = "/" + strings.SplitN(op, "_", 2)[1]
	case "list_categories":
		path = "/categories"
	case "list_discovery":
		path = "/admin/discovery"
	case "queue_discovery":
		path = "/admin/discovery"
		method = "POST"
	case "evaluate_company", "evaluate_relations":
		path = "/admin/research/" + op
		method = "POST"
	case "list_decisions":
		path = "/admin/research/decisions"
	case "list_verification_reviews", "resolve_verification_review":
		path = "/admin/research/reviews"
		if op == "resolve_verification_review" {
			method = "POST"
		}
	case "get_verification_review":
		if len(id) != 36 || uuid.Validate(id) != nil {
			return nil, errors.New("invalid id")
		}
		path = "/admin/research/reviews/" + id
	case "verify_company":
		path = "/admin/research/verify"
		method = "POST"
	case "promote_relation":
		path = "/admin/research/promote"
		method = "POST"
	case "start_case":
		path = "/admin/case-research"
		method = "POST"
	default:
		if len(id) != 36 || uuid.Validate(id) != nil {
			return nil, errors.New("expected UUID")
		}
		switch op {
		case "get_edge":
			path = "/edges/" + id
		case "get_history":
			path = "/admin/discovery/" + id + "/history"
		case "get_discovery":
			path = "/admin/discovery/" + id
		case "get_trace":
			path = "/admin/posts/" + id + "/trace"
		case "get_raw_post":
			path = "/admin/posts/" + id
		case "get_private_edge":
			path = "/admin/edges/" + id
		case "get_case":
			path = "/admin/case-research/" + id
		case "case_paths":
			path = "/admin/case-research/" + id + "/paths"
		default:
			return nil, errors.New("unknown operation")
		}
	}
	if len(q.Encode()) > 4096 {
		return nil, errors.New("filters too long")
	}
	var data []byte
	if method == "POST" {
		var err error
		data, err = json.Marshal(body)
		if err != nil || len(data) > 16384 {
			return nil, errors.New("invalid request body")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path+"?"+q.Encode(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(path, "/admin/") {
		if c.session == "" {
			return nil, errors.New("admin session required")
		}
		req.AddCookie(&http.Cookie{Name: "session", Value: c.session})
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		return nil, errors.New("Core request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 202 {
		return nil, errors.New(http.StatusText(res.StatusCode))
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1+128<<10))
	if err != nil || len(b) > 128<<10 || !json.Valid(b) {
		return nil, errors.New("invalid or oversized Core response, narrow the request")
	}
	return b, nil
}
