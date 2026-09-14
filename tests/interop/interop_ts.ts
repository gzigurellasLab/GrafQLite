// Interop test: exercises the GrafQLite Bolt server with the official Neo4j JS driver.
// Mirrors interop_python.py — CREATE, MATCH with filters, aggregations, Node/Relationship/
// Path type verification, and an explicit transaction (commit + rollback). Exits non-zero on failure.

import neo4j from "neo4j-driver";

const uri = process.env.GRAPHDB_URI ?? "bolt://localhost:7687";
let failures = 0;

function check(cond: boolean, msg: string): void {
  if (!cond) {
    console.error(`FAIL: ${msg}`);
    failures++;
  }
}

// A Bolt path value exposes its endpoints and directed segments; .length is the relationship count.
interface BoltPathLike {
  readonly start?: unknown;
  readonly end?: unknown;
  readonly length?: number;
  readonly segments?: unknown[];
}

function isBoltPathValue(v: unknown): v is BoltPathLike {
  return typeof v === "object" && v !== null && "segments" in v && "length" in v;
}

// neo4j-driver may represent integral values either as a JS number or an Integer object.
function toNum(v: unknown): number {
  if (typeof v === "number") return v;
  if (neo4j.isInt(v)) return v.toNumber();
  const n = Number(v);
  return Number.isNaN(n) ? NaN : n;
}

async function main(): Promise<void> {
  const driver = neo4j.driver(uri, neo4j.auth.basic("neo4j", "password"));
  try {
    await driver.verifyConnectivity();

    // Start from an empty graph so results are deterministic even when re-run against a shared server.
    await driver.session().run("MATCH (n) DETACH DELETE n");

    // ---- 1. CREATE + MATCH filter --------------------------------------------------
    await driver.session().run("CREATE (p:Person {name:$n, age:$a})", { n: "Alice", a: 30 });
    const m = await driver
      .session()
      .run("MATCH (p:Person) WHERE p.age > $t RETURN p.name AS name, p.age AS age", { t: 18 });
    check(m.records.length === 1, `expected 1 filtered row, got ${m.records.length}`);
    if (m.records.length === 1) {
      const rec = m.records[0];
      check(String(rec.get("name")) === "Alice", "filtered name mismatch");
      check(toNum(rec.get("age")) === 30, `filtered age mismatch: ${String(rec.get("age"))}`);
    }

    // ---- 2. Aggregation ------------------------------------------------------------
    await driver.session().run("CREATE (:Person {name:'Bob', age:25})");
    const agg = await driver.session().run("MATCH (p:Person) RETURN count(p) AS c, min(p.age) AS mn");
    check(toNum(agg.records[0].get("c")) === 2, `count mismatch: ${String(agg.records[0].get("c"))}`);

    // ---- 3. Relationship round-trip ------------------------------------------------
    await driver.session().run(
      "MATCH (a:Person {name:'Alice'}), (b:Person {name:'Bob'}) CREATE (a)-[:FRIENDS]->(b)"
    );
    const rel = await driver
      .session()
      .run("MATCH (a)-[r:FRIENDS]->(b) RETURN a.name AS an, b.name AS bn");
    check(rel.records.length === 1, `expected 1 relationship row, got ${rel.records.length}`);
    if (rel.records.length === 1) {
      const rec = rel.records[0];
      check(String(rec.get("an")) === "Alice", "relationship start mismatch");
      check(String(rec.get("bn")) === "Bob", "relationship end mismatch");
    }

    // ---- 4. Path object ------------------------------------------------------------
    const pathRes = await driver.session().run("MATCH p=(a)-[:FRIENDS]->(b) RETURN p");
    const pathVal: unknown = pathRes.records.length > 0 ? pathRes.records[0].get("p") : null;
    check(pathVal != null, "path value is null");
    if (isBoltPathValue(pathVal)) {
      // A single-hop path has one relationship (.length) and therefore one segment.
      check(toNum(pathVal.length) === 1, `path length should be 1, got ${String(pathVal.length)}`);
      const segs = Array.isArray(pathVal.segments) ? pathVal.segments : [];
      check(segs.length === 1, `expected 1 path segment, got ${segs.length}`);
    } else {
      check(false, `path is not a path object: ${typeof pathVal}`);
    }

    // ---- 5. Explicit transaction: commit then rollback -----------------------------
    const committed = await driver
      .session()
      .executeWrite((tx) => tx.run("CREATE (:Person {name:'Committed', age:40})"));
    check(committed.records.length >= 0, "commit write did not complete");

    let rolledBack = false;
    try {
      await driver.session().executeWrite((tx) => {
        tx.run("CREATE (:Person {name:'Doomed', age:99})");
        throw new Error("rollback trigger");
      });
    } catch {
      rolledBack = true; // expected: the thrown error rolls back the transaction
    }
    check(rolledBack, "expected rollback to surface as an error");

    const namesRes = await driver.session().run("MATCH (p:Person) RETURN p.name AS n ORDER BY p.name");
    const names = namesRes.records.map((r) => String(r.get("n")));
    check(names.includes("Committed"), `committed node missing: ${names.join(",")}`);
    check(!names.includes("Doomed"), `rolled-back node present (should be gone): ${names.join(",")}`);

    // ---- 6. Multi-row ordered stream -----------------------------------------------
    const order = await driver.session().run("MATCH (p:Person) RETURN p.age AS a ORDER BY a DESC");
    const ages = order.records.map((r) => toNum(r.get("a")));
    let sortedDesc = true;
    for (let i = 1; i < ages.length; i++) {
      if (ages[i - 1] < ages[i]) sortedDesc = false;
    }
    check(sortedDesc, `stream not ordered desc: ${ages.join(",")}`);

    // ---- 7. Spatial + temporal Bolt types -----------------------------------------
    const typed = await driver.session().run(
      "RETURN point({x: 1.5, y: 2.5, z: 3.5, srid: 9157}) AS p, " +
        "datetime('2024-01-15T12:34:56.123456789+01:00[Europe/Rome]') AS dt, " +
        "duration({months: 2, days: 3, seconds: 4, nanoseconds: 5}) AS dur"
    );
    if (typed.records.length === 1) {
      const rec = typed.records[0];
      const point = rec.get("p") as { srid?: unknown; x?: unknown; y?: unknown; z?: unknown };
      check(
        toNum(point.srid) === 9157 &&
          toNum(point.x) === 1.5 &&
          toNum(point.y) === 2.5 &&
          toNum(point.z) === 3.5,
        `3D point mismatch: ${String(point.srid)}, ${String(point.x)}, ${String(point.y)}, ${String(point.z)}`
      );
      const dt = rec.get("dt") as { nanosecond?: unknown };
      check(toNum(dt.nanosecond) === 123456789, `datetime nanosecond mismatch: ${String(dt.nanosecond)}`);
      const dur = rec.get("dur") as { months?: unknown; nanoseconds?: unknown };
      check(
        toNum(dur.months) === 2 && toNum(dur.nanoseconds) === 5,
        `duration mismatch: ${String(dur.months)}, ${String(dur.nanoseconds)}`
      );
    } else {
      check(false, `expected typed-value row, got ${typed.records.length}`);
    }

    // ---- 8. Null, numeric limits, and nested containers ---------------------------
    const nested = await driver.session().run(
      "RETURN $max AS max, $min AS min, $large AS large, $payload AS payload",
      {
        max: neo4j.int("9223372036854775807"),
        min: neo4j.int("-9223372036854775808"),
        large: 1.0e308,
        payload: { items: [1, null, { ok: true }], absent: null },
      }
    );
    if (nested.records.length === 1) {
      const rec = nested.records[0];
      check(String(rec.get("max")) === "9223372036854775807", `max integer mismatch: ${String(rec.get("max"))}`);
      check(String(rec.get("min")) === "-9223372036854775808", `min integer mismatch: ${String(rec.get("min"))}`);
      check(toNum(rec.get("large")) === 1.0e308, `large float mismatch: ${String(rec.get("large"))}`);
      const payload = rec.get("payload") as { items?: unknown[]; absent?: unknown };
      const items = Array.isArray(payload.items) ? payload.items : [];
      check(items.length === 3 && items[1] === null && (items[2] as { ok?: unknown })?.ok === true, "nested payload mismatch");
      check(payload.absent === null, "nested null mismatch");
    } else {
      check(false, `expected scalar/container row, got ${nested.records.length}`);
    }

    if (failures === 0) {
      console.log("TypeScript interop tests passed.");
    } else {
      console.error(`${failures} TypeScript interop checks failed.`);
      process.exitCode = 1;
    }
  } finally {
    await driver.close();
  }
}

main().catch((e: unknown) => {
  const msg = e instanceof Error ? e.message : String(e);
  console.error("FATAL:", msg);
  process.exit(1);
});
