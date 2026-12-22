package voice

import _ "embed" // for the built-in persona

// DefaultPersona is the built-in persona, the single source of Goose's character.
//
//go:embed assets/persona.md
var DefaultPersona string
