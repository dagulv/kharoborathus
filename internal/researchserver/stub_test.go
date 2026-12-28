package researchserver

import (
	"context"
	"encoding/json"
	"fmt"
)

type stubTools map[string]func(args) (any, error)

func (s stubTools) Call(_ context.Context, op string, a any) (json.RawMessage, error) {
	f, ok := s[op]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", op)
	}
	// Numbers and nested maps must look as they do over MCP.
	b, e := json.Marshal(a)
	if e != nil {
		return nil, e
	}
	var in args
	if e = json.Unmarshal(b, &in); e != nil {
		return nil, e
	}
	out, e := f(in)
	if e != nil {
		return nil, e
	}
	return json.Marshal(out)
}
