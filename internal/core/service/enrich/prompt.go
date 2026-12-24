package enrich

import (
	"embed"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
)

const (
	maxTagKeys    = 300
	maxArticleLLM = 20_000
)

//go:embed prompts/*.md
var promptFiles embed.FS

var prompts = template.Must(template.New("").
	Funcs(template.FuncMap{"join": strings.Join}).
	ParseFS(promptFiles, "prompts/*.md"))

// Static, so DeepSeek can cache it across calls.
var systemPrompt = mustRender("enrich_system_prompt", map[string]any{"Events": discovery.EventsSystemPrompt})

var graphSystemPrompt = mustRender("enrich_system_prompt", map[string]any{"Events": discovery.EventsSystemPrompt, "Graph": domain.EdgeTypes})

func promptsFor(post domain.Post, keys, qualityKeys, categoryKeys, entityKeys []string, graph bool) (string, string, error) {
	system := systemPrompt
	var published string
	if graph {
		system = graphSystemPrompt
		published = postgres.PostTime(post).Format(time.RFC3339)
	}
	markdown := post.Content
	events, err := discovery.EventsUserPrompt(qualityKeys)
	if err != nil {
		return "", "", err
	}

	if r := []rune(markdown); len(r) > maxArticleLLM {
		markdown = string(r[:maxArticleLLM])
	}

	user, err := render("enrich_user_prompt", map[string]any{
		"Lang":       post.Lang,
		"Keys":       keys[:min(len(keys), maxTagKeys)],
		"EntityKeys": entityKeys,
		"Events":     events,
		"Categories": categoryKeys,
		"Title":      post.Title,
		"Authors":    post.Authors,
		"Article":    markdown,
		"Published":  published,
	})
	return system, user, err
}

func render(name string, data any) (string, error) {
	var b strings.Builder

	if err := prompts.ExecuteTemplate(&b, name, data); err != nil {
		return "", fmt.Errorf("err render %s: %w", name, err)
	}

	return strings.TrimSpace(b.String()), nil
}

func mustRender(name string, data any) string {
	s, err := render(name, data)
	if err != nil {
		panic(err)
	}

	return s
}
