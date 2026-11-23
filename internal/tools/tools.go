// Package tools holds the harness tool definitions ratchet gives agents.
package tools

import _ "embed"

// OmpValidate is the omp extension that exposes `ratchet tool validate` to
// an agent as the ratchet_validate tool.
//
//go:embed omp-validate.ts
var OmpValidate []byte
