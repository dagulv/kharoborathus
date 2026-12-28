package research

import _ "embed"

//go:embed cordis.patch.yml
var Patch []byte

//go:embed task.md
var Task string

//go:embed company.md
var Company string

//go:embed session.md
var Session string

// SessionPatch is Patch without the MCP client.
//
//go:embed session.patch.yml
var SessionPatch []byte
