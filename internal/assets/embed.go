package assets

import _ "embed"

//go:embed prompt.md
var PromptMD string

//go:embed model-icons.json
var ModelIconsJSON []byte

//go:embed model-icons.LICENSE
var ModelIconsLicense string
