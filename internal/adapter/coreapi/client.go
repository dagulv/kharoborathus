// Package coreapi provides bounded Kharoborathus REST clients.
package coreapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
)

type Client struct{ base string }

var noRedirect = http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var ErrMissing = errors.New("no public record")

func New(base string) (Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Client{}, errors.New("set KHARO_API to the public API base URL")
	}
	return Client{strings.TrimRight(base, "/")}, nil
}

func (c Client) get(ctx context.Context, path string, q url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return ErrMissing
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

type Page struct {
	Changes []domain.Change
	Cursor  string
}

func (c Client) Changes(ctx context.Context, after string) (Page, error) {
	var p Page
	err := c.get(ctx, "/changes", url.Values{"after": {after}, "limit": {"100"}}, &p)
	return p, err
}
func (c Client) Event(ctx context.Context, id string) (domain.EventDetail, error) {
	var d domain.EventDetail
	if uuid.Validate(id) != nil {
		return d, errors.New("invalid event id")
	}
	err := c.get(ctx, "/events/"+id, nil, &d)
	if err == nil && (d.ID != id || d.Entity == "" || d.EntityID == "" || d.Action == "") {
		err = errors.New("invalid event response")
	}
	return d, err
}

// Lookup restricts the model to these resources and bounds list sizes.
func (c Client) Lookup(ctx context.Context, resource, id, entity string) (json.RawMessage, error) {
	q := url.Values{"limit": {"10"}}
	switch resource {
	case "posts", "events", "entities":
	default:
		return nil, errors.New("unknown resource")
	}
	path := "/" + resource
	if id != "" {
		if id == "." || id == ".." || strings.ContainsAny(id, "/%?#\\") || (resource != "entities" && uuid.Validate(id) != nil) {
			return nil, errors.New("invalid identifier")
		}
		path += "/" + url.PathEscape(id)
	} else if entity != "" {
		q.Set("entity", entity)
	}
	var raw json.RawMessage
	err := c.get(ctx, path, q, &raw)
	if len(raw) > 128<<10 {
		return nil, errors.New("result too large, narrow the request")
	}
	return raw, err
}
