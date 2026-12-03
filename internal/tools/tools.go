// Package tools holds the harness tool definitions ratchet gives agents.
package tools

import _ "embed"

// OmpValidate is the omp extension that exposes `ratchet tool validate` to
// an agent as the ratchet_validate tool.
//
//go:embed omp-validate.ts
var OmpValidate []byte

// OmpLab is the omp extension that exposes ratchet's lab tools (calc,
// lab_catalog, lab_observe, lab_hypothesis, lab_conclude) to an agent: it
// registers those listed in RATCHET_LAB_TOOLS.
//
//go:embed omp-lab.ts
var OmpLab []byte
