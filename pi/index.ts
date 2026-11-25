import { createHash } from "node:crypto";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { StringEnum } from "@earendil-works/pi-ai";
import { Type } from "typebox";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

// ---------------------------------------------------------------------------
// Configuration
//
// Env overrides:
//   PI_MEMORY_DB   - database file (default: ~/.pi/memory/memory.gqlite)
//   PI_MEMORY_GQL  - path to the gql binary
//   PI_MEMORY_REPO - path to the GrafQLite repo (for auto-build)
//
// The extension talks to the engine exclusively through the `gql` CLI, one
// short-lived process per call. All calls are serialized in-process because
// the engine is single-writer (advisory lock, fail-fast on contention); a
// single retry covers cross-session contention.
// ---------------------------------------------------------------------------

function repoRoot(): string | null {
	if (process.env.PI_MEMORY_REPO) return process.env.PI_MEMORY_REPO;
	try {
		const here = dirname(fileURLToPath(import.meta.url));
		let candidate = here;
		while (true) {
			if (existsSync(join(candidate, "go.mod"))) return candidate;
			const parent = dirname(candidate);
			if (parent === candidate) break;
			candidate = parent;
		}
	} catch {
		// The extension can still use an installed `gql` binary.
	}
	return null;
}

const REPO_ROOT = repoRoot();
const DB_PATH =
	process.env.PI_MEMORY_DB ?? join(homedir(), ".pi", "memory", "memory.gqlite");
const INDEX_NAME = "memory_text";
const FULLTEXT_DDL = `CREATE FULLTEXT INDEX ${INDEX_NAME} IF NOT EXISTS FOR (n:Memory) ON EACH [n.content]`;
const OUTPUT_CAP = 16000;

function resolveBinary(): string | null {
	const candidates = [
		process.env.PI_MEMORY_GQL,
		join(homedir(), ".pi", "memory", "bin", "gql"),
		REPO_ROOT ? join(REPO_ROOT, "bin", "gql") : null,
	].filter((p): p is string => !!p);
	for (const candidate of candidates) {
		const c = isAbsolute(candidate) ? candidate : resolve(candidate);
		if (existsSync(c) && statSync(c).isFile()) return c;
	}
	const lookup = process.platform === "win32" ? "where.exe" : "which";
	const which = spawnSync(lookup, ["gql"], { encoding: "utf8" });
	if (which.status === 0) {
		const found = which.stdout.trim().split(/\r?\n/)[0];
		if (found) return found;
	}
	return null;
}

type GqlResult = {
	code: number;
	stdout: string;
	stderr: string;
	killed?: boolean;
};

class GqlCommandError extends Error {
	constructor(
		readonly args: string[],
		readonly result: GqlResult,
	) {
		const diagnostic = (result.stderr || result.stdout).trim().slice(0, 1000);
		super(`gql ${args[0]} failed: ${diagnostic || `exit code ${result.code}`}`);
		this.name = "GqlCommandError";
	}
}

type SearchStrategy = "fulltext" | "tag" | "substring";

type SearchFailure = {
	strategy: SearchStrategy;
	remediation: string;
	error: Record<string, unknown>;
};

const SEARCH_STRATEGIES: SearchStrategy[] = ["fulltext", "tag", "substring"];

const STRATEGY_LABELS: Record<SearchStrategy, string> = {
	fulltext: "full-text",
	tag: "tag",
	substring: "substring",
};

const STRATEGY_REMEDIATION: Record<SearchStrategy, string> = {
	fulltext: `Verify the ${INDEX_NAME} full-text index exists, or rerun memory bootstrap.`,
	tag: "Verify the memory database and Memory-to-Tag TAGGED relationships are readable.",
	substring: "Check PI_MEMORY_DB and run `gql check <database>`.",
};

function structuredError(error: unknown): Record<string, unknown> {
	if (error instanceof GqlCommandError) {
		return {
			name: error.name,
			message: error.message,
			code: error.result.code,
			stderr: error.result.stderr.slice(0, 2000),
			stdout: error.result.stdout.slice(0, 2000),
			command: error.args[0],
			stack: error.stack,
		};
	}
	if (error instanceof Error) {
		const cause = (error as Error & { cause?: unknown }).cause;
		return {
			name: error.name,
			message: error.message,
			stack: error.stack,
			...(cause === undefined ? {} : { cause }),
		};
	}
	return { name: "UnknownError", message: String(error) };
}

function searchFailure(strategy: SearchStrategy, error: unknown): SearchFailure {
	return {
		strategy,
		remediation: STRATEGY_REMEDIATION[strategy],
		error: structuredError(error),
	};
}

function failureSummary(failures: SearchFailure[]): string {
	return failures
		.map(
			({ strategy, remediation, error }) =>
				`${STRATEGY_LABELS[strategy]} failed: ${String(error.message)} Remediation: ${remediation}`,
		)
		.join(" ");
}

// Serialize all engine access (single-writer store) and retry once on lock
// contention from another pi session.
let chain: Promise<unknown> = Promise.resolve();
function withLock<T>(fn: () => Promise<T>): Promise<T> {
	const run = chain.then(fn);
	chain = run.then(
		() => undefined,
		() => undefined,
	);
	return run;
}

let registered = false;

export default function (pi: ExtensionAPI) {
	if (registered) return;

	let bin: string | null = null;
	let ready = false;

	async function ensureBinary(): Promise<string> {
		if (bin) return bin;
		const found = resolveBinary();
		if (found) {
			bin = found;
			return bin;
		}
		if (!REPO_ROOT) {
			throw new Error(
				"gql binary not found; install GrafQLite and put `gql` on PATH, or set PI_MEMORY_GQL",
			);
		}
		const target = join(
			homedir(),
			".pi",
			"memory",
			"bin",
			process.platform === "win32" ? "gql.exe" : "gql",
		);
		mkdirSync(dirname(target), { recursive: true });
		const res = await pi.exec("go", ["build", "-o", target, "./cmd/graphdb"], {
			cwd: REPO_ROOT,
			timeout: 180000,
		});
		if (res.code !== 0) {
			throw new Error(
				`gql binary not found and auto-build failed: ${res.stderr.slice(0, 500)}`,
			);
		}
		bin = target;
		return target;
	}

	async function gql(args: string[], signal?: AbortSignal): Promise<GqlResult> {
		const b = await ensureBinary();
		return withLock(async () => {
			let res = await pi.exec(b, args, { signal, timeout: 30000 });
			if (res.code !== 0 && res.stderr.includes("already open")) {
				await new Promise((r) => setTimeout(r, 500));
				res = await pi.exec(b, args, { signal, timeout: 30000 });
			}
			if (res.code !== 0) {
				throw new GqlCommandError(args, res);
			}
			return res;
		});
	}

	function cap(text: string): string {
		if (text.length <= OUTPUT_CAP) return text;
		return (
			text.slice(0, OUTPUT_CAP) +
			`\n… [truncated, ${text.length - OUTPUT_CAP} more chars]`
		);
	}

	function parseRows(stdout: string): {
		columns: string[] | null;
		rows: any[][] | null;
	} {
		try {
			return JSON.parse(stdout);
		} catch {
			return { columns: null, rows: null };
		}
	}

	function formatMemories(rows: any[][]): string {
		const memories: any[] = [];
		const seen = new Set<string>();
		for (const row of rows) {
			for (const cell of row) {
				if (
					cell &&
					typeof cell === "object" &&
					Array.isArray(cell.labels) &&
					cell.labels.includes("Memory")
				) {
					const key = cell.properties?.id ?? `id:${cell.id}`;
					if (!seen.has(key)) {
						seen.add(key);
						memories.push(cell);
					}
				}
			}
		}
		if (memories.length === 0) return "No memories found.";
		const lines = memories.map((m) => {
			const p = m.properties ?? {};
			const tags: string[] = p.tags ?? [];
			return `- [${p.kind ?? "note"}] (${p.id ?? m.id}) ${p.content ?? ""}${tags.length ? ` tags: ${tags.join(", ")}` : ""}`;
		});
		return lines.join("\n");
	}

	function normalizedTags(tags: string[] | undefined): string[] {
		return [
			...new Set(
				(tags ?? [])
					.map((tag) => tag.trim().toLowerCase())
					.filter(Boolean),
			),
		].slice(0, 4);
	}

	function memoryId(content: string, kind: string, source: string | null): string {
		const digest = createHash("sha256")
			.update(`${kind}\0${content}\0${source ?? ""}`)
			.digest("hex")
			.slice(0, 20);
		return `m_${digest}`;
	}

	async function bootstrap(ctx: {
		ui: {
			notify: (m: string, t?: string) => void;
			setStatus: (k: string, v: string) => void;
		};
	}): Promise<void> {
		if (ready) return;
		try {
			await ensureBinary();
			mkdirSync(dirname(DB_PATH), { recursive: true });
			if (!existsSync(DB_PATH)) {
				await gql(["init", DB_PATH]);
			}
			await gql(["exec", DB_PATH, FULLTEXT_DDL]);
			const statsRes = await gql(["stats", DB_PATH]);
			const s = JSON.parse(statsRes.stdout);
			ctx.ui.setStatus("memory", `🧠 ${s.nodes ?? 0} memories`);
			ready = true;
		} catch (err) {
			ctx.ui.notify(`memory bootstrap failed: ${(err as Error).message}`, "error");
		}
	}

	pi.on("session_start", async (_event, ctx) => {
		await bootstrap(ctx);
	});

	// -- memory_remember -------------------------------------------------------
	pi.registerTool({
		name: "memory_remember",
		label: "Memory remember",
		description:
			"Save a fact, decision, preference, task or project note to persistent long-term memory (GrafQLite graph). Use when the user states something that must survive across sessions.",
		promptSnippet: "Save facts, decisions and preferences to long-term memory",
		promptGuidelines: [
			"Use memory_remember when the user states a durable fact, decision, preference or project detail; write content as one self-contained sentence and add 1-4 short topic tags.",
		],
		parameters: Type.Object({
			content: Type.String({
				description: "What to remember, as one self-contained sentence",
				minLength: 1,
			}),
			kind: Type.Optional(
				StringEnum(["fact", "decision", "preference", "task", "project", "note"]),
			),
			tags: Type.Optional(
				Type.Array(Type.String({ minLength: 1 }), {
					description: "1-4 short topic tags",
					maxItems: 4,
				}),
			),
			source: Type.Optional(
				Type.String({ description: "Where it came from (file, URL, person)" }),
			),
		}),
		async execute(_toolCallId, params, signal, _onUpdate, ctx) {
			await bootstrap(ctx);
			const content = params.content.trim();
			if (!content) throw new Error("content must not be empty");
			const kind = params.kind ?? "note";
			const source = params.source?.trim() || null;
			const tags = normalizedTags(params.tags);
			const id = memoryId(content, kind, source);
			const query = `
MERGE (m:Memory {id: $id})
ON CREATE SET m.created = $ts
SET m.content = $content, m.kind = $kind, m.source = $source, m.tags = $tags, m.updated = $ts
WITH m UNWIND $tags AS tag
MERGE (t:Tag {name: tag})
MERGE (m)-[:TAGGED]->(t)
WITH m
RETURN count(DISTINCT m) AS ok
`;
			const res = await gql(
				[
					"exec",
					DB_PATH,
					query,
					"--params",
					JSON.stringify({
						id,
						ts: Date.now(),
						content,
						kind,
						source,
						tags,
					}),
				],
				signal,
			);
			return {
				content: [{ type: "text", text: `Remembered as ${id}: ${content}` }],
				details: { id, output: res.stdout.slice(0, 500) },
			};
		},
	});

	// -- memory_recall ---------------------------------------------------------
	pi.registerTool({
		name: "memory_recall",
		label: "Memory recall",
		description:
			"Search long-term memory: full-text over stored memories, then tag match, then substring scan. Reports clean misses only after successful searches and identifies degraded or failed strategies with remediation hints.",
		promptSnippet: "Search long-term memory for previously saved facts",
		promptGuidelines: [
			"Use memory_recall before assuming you know project facts, decisions or preferences; search with short keywords rather than full sentences.",
		],
		parameters: Type.Object({
			query: Type.String({ description: "Search keywords" }),
			limit: Type.Optional(
				Type.Number({ description: "Max results, default 10" }),
			),
		}),
		async execute(_toolCallId, params, signal, _onUpdate, ctx) {
			await bootstrap(ctx);
			const q = params.query.trim();
			if (!q) {
				return {
					content: [{ type: "text", text: "Provide at least one search keyword." }],
				};
			}
			const requestedLimit = params.limit ?? 10;
			const limit = Number.isFinite(requestedLimit)
				? Math.min(Math.max(1, Math.trunc(requestedLimit)), 50)
				: 10;
			const failures: SearchFailure[] = [];
			const attempted: SearchStrategy[] = [];
			let match: { via: SearchStrategy; text: string } | null = null;

			const queries: Record<SearchStrategy, string> = {
				fulltext: `CALL db.index.fulltext.queryNodes("${INDEX_NAME}", $q) YIELD node, score RETURN node, score ORDER BY score DESC LIMIT ${limit}`,
				tag: `MATCH (m:Memory)-[:TAGGED]->(:Tag {name: $q}) RETURN m ORDER BY m.updated DESC LIMIT ${limit}`,
				substring: `MATCH (m:Memory) WHERE tolower(m.content) CONTAINS tolower($q) RETURN m ORDER BY m.updated DESC LIMIT ${limit}`,
			};

			for (const strategy of SEARCH_STRATEGIES) {
				attempted.push(strategy);
				try {
					const res = await gql(
						[
							"query",
							DB_PATH,
							queries[strategy],
							"--params",
							JSON.stringify({ q }),
						],
						signal,
					);
					const { rows } = parseRows(res.stdout);
					if (!rows) {
						throw new Error(
							`${STRATEGY_LABELS[strategy]} search returned invalid JSON output`,
						);
					}
					if (rows.length > 0) {
						match = { via: strategy, text: formatMemories(rows) };
						break;
					}
				} catch (error) {
					failures.push(searchFailure(strategy, error));
				}
			}

			if (match) {
				const details = {
					query: q,
					status: failures.length > 0 ? "degraded" : "ok",
					via: match.via,
					attempted,
					errors: failures,
				};
				const prefix =
					failures.length > 0
						? `Search degraded: ${failureSummary(failures)}\n\n`
						: "";
				return {
					content: [{ type: "text", text: `${prefix}(${match.via})\n${match.text}` }],
					details,
				};
			}

			if (failures.length === 0) {
				return {
					content: [{ type: "text", text: `No memories match "${q}".` }],
					details: { query: q, status: "miss", attempted, errors: [] },
				};
			}

			const allStrategiesFailed = failures.length === SEARCH_STRATEGIES.length;
			const status = allStrategiesFailed ? "error" : "degraded";
			const message = allStrategiesFailed
				? `Search failed: all memory search strategies failed for "${q}".`
				: `Search degraded: unable to determine whether memories match "${q}" because some search strategies failed.`;
			return {
				content: [
					{ type: "text", text: `${message}\n${failureSummary(failures)}` },
				],
				details: { query: q, status, attempted, errors: failures },
			};
		},
	});

	// -- memory_query ----------------------------------------------------------
	pi.registerTool({
		name: "memory_query",
		label: "Memory query",
		description:
			"Run arbitrary openCypher against long-term memory. Writes (CREATE/MERGE/SET/DELETE/...) are committed. Use for advanced lookups or maintenance; pass values via params, never by string interpolation.",
		promptSnippet: "Run openCypher queries against long-term memory",
		promptGuidelines: [
			"Use memory_query only for advanced openCypher over the memory graph (labels: Memory, Tag; relationship TAGGED); pass all literals through the params object.",
		],
		parameters: Type.Object({
			query: Type.String({ description: "openCypher query" }),
			params: Type.Optional(
				Type.Object(
					{},
					{
						description: "Named $params as a JSON object",
						additionalProperties: true,
					},
				),
			),
		}),
		async execute(_toolCallId, params, signal, _onUpdate, ctx) {
			await bootstrap(ctx);
			const query = params.query.trim();
			if (!query) throw new Error("query must not be empty");
			const res = await gql(
				[
					"exec",
					DB_PATH,
					query,
					"--params",
					JSON.stringify(params.params ?? {}),
				],
				signal,
			);
			const { columns, rows } = parseRows(res.stdout);
			if (!rows || rows.length === 0) {
				return { content: [{ type: "text", text: "Query OK, no rows." }] };
			}
			return {
				content: [
					{ type: "text", text: cap(JSON.stringify({ columns, rows }, null, 2)) },
				],
				details: { rowcount: rows.length },
			};
		},
	});

	// -- /memory command -------------------------------------------------------
	pi.registerCommand("memory", {
		description: "Long-term memory stats, or run openCypher: /memory <query>",
		async handler(args, ctx) {
			await bootstrap(ctx);
			try {
				const query = args.trim();
				if (query) {
					const res = await gql(["exec", DB_PATH, query, "--params", "{}"]);
					ctx.ui.notify(cap(res.stdout), "info");
				} else {
					const res = await gql(["stats", DB_PATH]);
					const s = JSON.parse(res.stdout);
					ctx.ui.notify(
						`🧠 memory: ${s.nodes ?? 0} nodes, ${s.relationships ?? 0} relationships — db at ${DB_PATH}`,
						"info",
					);
				}
			} catch (err) {
				ctx.ui.notify(`memory: ${(err as Error).message}`, "error");
			}
		},
	});

	registered = true;
}

export { DB_PATH, REPO_ROOT };
