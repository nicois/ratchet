// ratchet lab tools: an omp extension ratchet writes into each run directory
// (harness.lab_tools). Each tool runs `ratchet tool <name> --json <params>`.
// Ratchet decides which tools a role gets and lists them in RATCHET_LAB_TOOLS;
// only those are registered. The role, working directory, milestone and
// attempt come from the RATCHET_* environment ratchet gives the harness.
import { execFile } from "node:child_process";

type Def = {
	name: string;
	sub: string;
	label: string;
	description: string;
	parameters: object;
	timeoutMs: number;
};

const str = (description: string) => ({ type: "string", description });

const defs: Def[] = [
	{
		name: "calc",
		sub: "calc",
		label: "Calculate",
		timeoutMs: 30_000,
		description:
			"Exact arithmetic. Use it for EVERY offset, address, size, count, alignment, bit field or unit conversion " +
			"instead of working it out in your head: hand arithmetic on hex values is wrong surprisingly often. " +
			"One statement per line; `name = expr` keeps a value for later lines; `_` is the previous result. " +
			"Python syntax and precedence: + - * / // % ** << >> & | ^ ~, 0x/0b/0o literals, decimals. " +
			"Functions: align(x, n) (round up), align_down, bits(x, hi, lo), sext(x, n), s8/s16/s32, u8/u16/u32, " +
			"bswap16/bswap32, floordiv, pow, min, max, abs, round, trunc. Prints each result in hex and decimal.",
		parameters: {
			type: "object",
			properties: { expressions: str("e.g. \"base = 0x400D0020\\noff = 0x401AC368 - base\\nalign(off, 4)\"") },
			required: ["expressions"],
			additionalProperties: false,
		},
	},
	{
		name: "lab_catalog",
		sub: "lab-catalog",
		label: "Lab catalog",
		timeoutMs: 60_000,
		description:
			"List the lab's instruments (lab/instruments/<name>: small anchored programs that measure one thing) and its " +
			"hypotheses: open ones with their prediction and falsifier, concluded ones with their verdict and evidence. " +
			"Check it before measuring anything: an instrument may already answer your question, and a concluded " +
			"hypothesis is an established fact you can build on.",
		parameters: {
			type: "object",
			properties: { query: str("optional: only lines containing this text (case-insensitive)") },
			additionalProperties: false,
		},
	},
	{
		name: "lab_observe",
		sub: "lab-observe",
		label: "Observe",
		timeoutMs: 11 * 60_000,
		description:
			"Run a lab instrument and get its output as an observation. A worker's observations are recorded in the lab " +
			"notebook with an id (O<n>) that lab_conclude can cite. The instrument's anchor test runs first: if it " +
			"fails, the output cannot settle anything. Only instruments in the catalog can be run.",
		parameters: {
			type: "object",
			properties: {
				instrument: str("the instrument's name, as lab_catalog lists it"),
				args: { type: "array", items: { type: "string" }, description: "arguments for the instrument, one string each" },
			},
			required: ["instrument"],
			additionalProperties: false,
		},
	},
	{
		name: "lab_hypothesis",
		sub: "lab-hypothesis",
		label: "State hypothesis",
		timeoutMs: 60_000,
		description:
			"Record a hypothesis BEFORE you test it, and get its id (H<n>). Say what you believe, what an instrument will " +
			"show if it is true (prediction), and what it would show if it is false (falsifier). Only observations made " +
			"after this call can confirm or falsify it.",
		parameters: {
			type: "object",
			properties: {
				question: str("in an inquiry milestone: the question it addresses, Q1, Q2, ... (a confirmed or falsified verdict settles it)"),
				statement: str("what you believe is true, specific enough to be wrong"),
				prediction: str("what an instrument's output will show if the statement is true"),
				falsifier: str("what an instrument's output would show if the statement is false"),
			},
			required: ["statement", "prediction", "falsifier"],
			additionalProperties: false,
		},
	},
	{
		name: "lab_conclude",
		sub: "lab-conclude",
		label: "Conclude",
		timeoutMs: 60_000,
		description:
			"Record the verdict on an open hypothesis: confirmed, falsified or inconclusive, citing the observations " +
			"(O<n>) that decide it and how they compare with its prediction and falsifier. A falsified hypothesis is a " +
			"result, not a failure. A concluded hypothesis cannot be changed: state a new one to revise it.",
		parameters: {
			type: "object",
			properties: {
				hypothesis: str("the hypothesis id, e.g. H3"),
				verdict: { type: "string", enum: ["confirmed", "falsified", "inconclusive"] },
				observations: { type: "array", items: { type: "string" }, description: "observation ids, e.g. [\"O7\", \"O8\"]" },
				reasoning: str("how the observations compare with the prediction and the falsifier"),
			},
			required: ["hypothesis", "verdict", "reasoning"],
			additionalProperties: false,
		},
	},
];

export default function ratchetLab(pi: any) {
	const wanted = new Set((process.env.RATCHET_LAB_TOOLS || "").split(",").map((s) => s.trim()).filter(Boolean));
	const bin = process.env.RATCHET_BIN || "ratchet";
	for (const d of defs) {
		if (!wanted.has(d.name)) continue;
		pi.registerTool({
			name: d.name,
			label: d.label,
			description: d.description,
			parameters: d.parameters,
			async execute(_toolCallId: string, params: unknown, maybeSignal?: unknown) {
				const signal = maybeSignal instanceof AbortSignal ? maybeSignal : undefined;
				const json = JSON.stringify(params ?? {});
				const text = await new Promise<string>((resolve) => {
					execFile(
						bin,
						["tool", d.sub, "--json", json],
						{ encoding: "utf8", timeout: d.timeoutMs, maxBuffer: 4 << 20, signal },
						(err, stdout, stderr) => {
							let t = (stdout || "").trim();
							if (stderr && stderr.trim()) t += (t ? "\n" : "") + stderr.trim();
							if (err && !t) t = `ratchet tool ${d.sub} failed to run: ${err.message}`;
							resolve(t);
						},
					);
				});
				return { content: [{ type: "text", text }], details: {} };
			},
		});
	}
}
