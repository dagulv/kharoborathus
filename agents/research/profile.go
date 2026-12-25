package research

import _ "embed"

//go:embed cordis.patch.yml
var Patch []byte

//go:embed task.md
var Task string

//go:embed company.md
var Company string
