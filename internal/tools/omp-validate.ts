// ratchet_validate: an omp extension tool ratchet writes into each run
// directory (harness.validate_tool). It runs `ratchet tool validate`, which
// applies the checks ratchet will apply to this role's output files when the
// agent stops, so the agent can fix problems while it still has its context.
// The role, run and output directory come from the RATCHET_* environment
// ratchet gives the harness.
import { execFile } from "node:child_process";

export default function ratchetValidate(pi: any) {
	pi.registerTool({
		name: "ratchet_validate",
		label: "Validate output",
		description:
			"Check your output files exactly as ratchet will when you stop, and list every problem. " +
			"Call it as soon as you have a first draft of your files, fix what it reports, and call it " +
			"again before you finish. Takes no arguments.",
		parameters: { type: "object", properties: {}, additionalProperties: false },
		async execute(_toolCallId: string, _params: unknown, maybeSignal?: unknown) {
			const signal = maybeSignal instanceof AbortSignal ? maybeSignal : undefined;
			const bin = process.env.RATCHET_BIN || "ratchet";
			const text = await new Promise<string>((resolve) => {
				execFile(bin, ["tool", "validate"], { encoding: "utf8", timeout: 60_000, signal }, (err, stdout, stderr) => {
					let t = (stdout || "").trim();
					if (stderr && stderr.trim()) t += (t ? "\n" : "") + stderr.trim();
					if (err && !t) t = `ratchet tool validate failed to run: ${err.message}`;
					resolve(t);
				});
			});
			return { content: [{ type: "text", text }], details: {} };
		},
	});
}
