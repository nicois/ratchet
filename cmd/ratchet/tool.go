package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const toolUsage = "usage: ratchet tool validate [--role ROLE] [--out DIR] [--run-dir DIR]\n" +
	"       ratchet tool calc|lab-catalog|lab-observe|lab-hypothesis|lab-conclude --json PARAMS"

// cmdTool runs a tool an agent calls from inside its harness session. The
// harness exports the role's context (RATCHET_ROLE, RATCHET_RUN_DIR,
// RATCHET_OUT_DIR, RATCHET_WORKDIR, ...), so an agent's call needs no
// arguments beyond the tool's own parameters.
func cmdTool(args []string) (int, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return exitError, errors.New(toolUsage)
	}
	name, args := args[0], args[1:]
	if name != "validate" {
		return cmdLabTool(name, args)
	}
	var c common
	fs := newFlags("tool validate", &c)
	role := fs.String("role", os.Getenv("RATCHET_ROLE"), "the role whose output to check (default: $RATCHET_ROLE)")
	out := fs.String("out", os.Getenv("RATCHET_OUT_DIR"), "the role's output directory (default: $RATCHET_OUT_DIR)")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	if c.runDir == "" {
		c.runDir = os.Getenv("RATCHET_RUN_DIR")
	}
	if *role == "" || *out == "" {
		return exitError, errors.New("--role and --out are required outside a ratchet agent session")
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	note, verr := r.ValidateOutput(*role, *out)
	if verr != nil {
		fmt.Printf("NOT VALID: ratchet would reject the files in %s. Fix each problem, then call validate again:\n", *out)
		for _, p := range strings.Split(verr.Error(), "; ") {
			for _, line := range strings.Split(p, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					fmt.Printf("- %s\n", line)
				}
			}
		}
		if note != "" {
			fmt.Println("\n" + note)
		}
		return exitError, nil
	}
	fmt.Printf("VALID: the files in %s pass ratchet's checks for the %s role.", *out, *role)
	if note != "" {
		fmt.Print(" " + note)
	}
	fmt.Println()
	return exitOK, nil
}
