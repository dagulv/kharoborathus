package domain

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

const CasePolicy = "equity-v1"

type CaseRequest struct {
	Company     string         `json:"company,omitempty"`
	Debate      string         `json:"debate,omitempty"`
	Driver      string         `json:"driver,omitempty"`
	Countercase string         `json:"countercase,omitempty"`
	Falsifier   string         `json:"falsifier,omitempty"`
	Mode        string         `json:"mode,omitempty"`
	KnownAt     string         `json:"knownAt,omitempty"`
	ValidAt     string         `json:"validAt,omitempty"`
	Claims      []string       `json:"claims"`
	Languages   []string       `json:"languages"`
	Thresholds  []Threshold    `json:"thresholds"`
	Periods     []FiscalPeriod `json:"periods"`
	MaxHops     int            `json:"maxHops,omitempty"`
	MaxQueries  int            `json:"maxQueries,omitempty"`
}
type Threshold struct {
	Kind string `json:"kind,omitempty"`
	Date string `json:"date,omitempty"`
	Test string `json:"test,omitempty"`
}
type FiscalPeriod struct {
	Kind  string `json:"kind,omitempty"`
	Label string `json:"label,omitempty"`
	End   string `json:"end"`
}
type CaseQuestion struct {
	Key              string   `json:"key,omitempty"`
	Section          string   `json:"section,omitempty"`
	Claim            string   `json:"claim,omitempty"`
	Side             string   `json:"side,omitempty"`
	Driver           string   `json:"driver,omitempty"`
	Period           string   `json:"period,omitempty"`
	Owner            string   `json:"owner,omitempty"`
	Status           string   `json:"status,omitempty"`
	Gap              string   `json:"gap,omitempty"`
	NextCheck        string   `json:"nextCheck,omitempty"`
	NextQuestion     string   `json:"nextQuestion,omitempty"`
	Priority         int      `json:"priority,omitempty"`
	Documents        int      `json:"documents,omitempty"`
	SupportOrigins   int      `json:"supportOrigins,omitempty"`
	ChallengeOrigins int      `json:"challengeOrigins,omitempty"`
	UnknownOrigins   int      `json:"unknownOrigins,omitempty"`
	Excluded         int      `json:"excluded,omitempty"`
	EvidenceIDs      []string `json:"evidenceIDs"`
	Conflicts        []string `json:"conflicts"`
	Types            []string `json:"types"`
	Terms            []string `json:"terms"`
}
type CaseEvidence struct {
	Fields     map[string]CaseOriginCount `json:"fieldOrigins,omitempty"`
	Historical bool                       `json:"historical,omitempty"`

	Rank        float64           `json:"rank,omitempty"`
	FromName    string            `json:"fromName,omitempty"`
	ToName      string            `json:"toName,omitempty"`
	ID          string            `json:"id,omitempty"`
	Kind        string            `json:"kind,omitempty"`
	PostID      string            `json:"postID,omitempty"`
	Digest      string            `json:"digest,omitempty"`
	Quote       string            `json:"quote,omitempty"`
	SourceID    string            `json:"sourceID,omitempty"`
	URL         string            `json:"url,omitempty"`
	Lang        string            `json:"lang,omitempty"`
	Origin      string            `json:"origin,omitempty"`
	Group       string            `json:"group,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	From        string            `json:"from,omitempty"`
	To          string            `json:"to,omitempty"`
	Type        string            `json:"type,omitempty"`
	Occurrence  string            `json:"occurrence,omitempty"`
	Statement   string            `json:"statement,omitempty"`
	Qualifier   string            `json:"qualifier,omitempty"`
	ExpectedTo  string            `json:"expectedTo,omitempty"`
	Revision    int64             `json:"revision"`
	Start       int               `json:"start"`
	End         int               `json:"end"`
	Trusted     bool              `json:"trusted,omitempty"`
	Active      bool              `json:"active,omitempty"`
	Disputed    bool              `json:"disputed,omitempty"`
	Private     bool              `json:"private,omitempty"`
	Terminal    bool              `json:"terminal,omitempty"`
	PublishedAt time.Time         `json:"publishedAt"`
	RecordedAt  time.Time         `json:"recordedAt"`
	ValidFrom   *time.Time        `json:"validFrom"`
	ValidTo     *time.Time        `json:"validTo"`
	Props       map[string]any    `json:"props"`
	Support     map[string]string `json:"support"`
	Context     []string          `json:"context"`
	Members     []string          `json:"members"`
}
type CasePath struct {
	Target   string   `json:"target,omitempty"`
	Nodes    []string `json:"nodes"`
	Legs     []string `json:"legs"`
	Strength int      `json:"strength,omitempty"`
}
type CaseSnapshot struct {
	GraphAvailable bool `json:"graphAvailable"`

	KnownAt            time.Time      `json:"knownAt"`
	ValidAt            string         `json:"validAt,omitempty"`
	AttributionVersion string         `json:"attributionVersion,omitempty"`
	Fingerprint        string         `json:"fingerprint,omitempty"`
	Questions          []CaseQuestion `json:"questions"`
	Evidence           []CaseEvidence `json:"evidence"`
	Paths              []CasePath     `json:"paths"`
	Limits             []string       `json:"limits"`
}
type CaseRun struct {
	Rounds []time.Time `json:"roundCutoffs,omitempty"`

	ID          string        `json:"id,omitempty"`
	CompanyID   string        `json:"companyID,omitempty"`
	Status      string        `json:"status,omitempty"`
	StopReason  string        `json:"stopReason,omitempty"`
	Policy      string        `json:"policy,omitempty"`
	Request     CaseRequest   `json:"request"`
	CreatedAt   time.Time     `json:"createdAt"`
	Deadline    time.Time     `json:"deadline"`
	Generation  int64         `json:"generation"`
	Round       int           `json:"round,omitempty"`
	Attempts    int           `json:"attempts,omitempty"`
	Tasks       int           `json:"tasks,omitempty"`
	FilterCalls int           `json:"filterCalls,omitempty"`
	Pending     int           `json:"pending,omitempty"`
	Stalled     int           `json:"stalled,omitempty"`
	Result      *CaseSnapshot `json:"result"`
}
type CaseDocument struct {
	ID          string    `json:"id,omitempty"`
	SourceID    string    `json:"sourceID,omitempty"`
	Digest      string    `json:"digest,omitempty"`
	URL         string    `json:"url,omitempty"`
	Lang        string    `json:"lang,omitempty"`
	Content     string    `json:"content,omitempty"`
	Origin      string    `json:"origin,omitempty"`
	Group       string    `json:"group,omitempty"`
	Revision    int64     `json:"revision"`
	Trusted     bool      `json:"trusted,omitempty"`
	PublishedAt time.Time `json:"publishedAt"`
	RecordedAt  time.Time `json:"recordedAt"`
	Rank        float64   `json:"rank"`
}
type CaseNode struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind,omitempty"`
}
type CaseFamily struct {
	From      CaseNode    `json:"from"`
	To        CaseNode    `json:"to"`
	Facts     []Assertion `json:"facts"`
	Documents map[string]CaseDocument
}
type CaseTask struct {
	Key    string `json:"key,omitempty"`
	Terms  string `json:"terms,omitempty"`
	Lang   string `json:"lang,omitempty"`
	Window string `json:"window,omitempty"`
}

// CaseHash is used only for typed, JSON-representable policy inputs.
func CaseHash(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type CaseOriginCount struct {
	Support   int `json:"support"`
	Challenge int `json:"challenge"`
	Unknown   int `json:"unknown"`
}
