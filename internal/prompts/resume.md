## Ratchet stopped you before your output was complete
You ran out of time. Your instructions are earlier in this session and still apply, and so does everything you have already read and worked out: do NOT repeat that reading or research.

Write your output files in {{.OutDir}} NOW, from what you already know, within your first few minutes. Whatever you wrote before is still there: complete and fix it rather than starting over. Only then, if time remains, check anything you were unsure of.

What ratchet found wrong with your output:
{{.Feedback}}

You will be STOPPED again at {{.Deadline}} (about {{.RoleMinutes}} minutes from now).
{{if .ValidateTool}}
Call the `{{.ValidateTool}}` tool as soon as your files are written: it checks them exactly as ratchet will. Fix what it reports; finish only when it says VALID.
{{end}}