package domain

// Registry entries are operator-reviewed, never extracted from an article.
type RegistryIssuer struct {
	Company     string `json:"company"`
	Name        string `json:"name"`
	Ticker      string `json:"ticker"`
	Instrument  int64  `json:"instrument"`
	ISIN        string `json:"isin"`
	OrgNr       string `json:"orgnr"`
	RegistryURL string `json:"registryUrl"`
}

// ResearchTarget is what the research job behind a discovery post asks for.
type ResearchTarget struct {
	Company string
	List    bool
	Origins []string
}
type DirectoryIdentity struct {
	Instrument int64  `json:"instrument"`
	ISIN       string `json:"isin"`
	Ticker     string `json:"ticker"`
	Source     string `json:"source"`
}
type RelationReview struct {
	RawID           string `json:"rawId"`
	Revision        int64  `json:"revision"`
	Digest          string `json:"digest"`
	From            string `json:"from"`
	To              string `json:"to"`
	Type            string `json:"type"`
	Quote           string `json:"quote"`
	CounterpartyKey string `json:"counterpartyKey"`
	ReviewURL       string `json:"reviewUrl"`
}

type Evaluation struct {
	ExpectedTicker string              `json:"expectedTicker,omitempty"`
	ExpectedISIN   string              `json:"expectedISIN,omitempty"`
	Alternatives   []DirectoryIdentity `json:"alternatives,omitempty"`
	DirectoryIdentity
	Company string `json:"company"`
}
type Decision struct {
	ID          string `json:"id"`
	Fingerprint string `json:"version"`
	Outcome     string `json:"outcome"`
	Reason      string `json:"reason"`
	Edge        string `json:"edgeId,omitempty"`
	Human       bool   `json:"human,omitempty"`
	Reused      bool   `json:"reused,omitempty"`
}
type Evaluated struct {
	Total  int `json:"total"`
	Reused int `json:"reused"`
}
type Resolution struct {
	Candidate string `json:"candidate,omitempty"`
	ID        string `json:"id"`
	Version   string `json:"version"`
	Action    string `json:"action"`
	Reason    string `json:"reason"`
}
