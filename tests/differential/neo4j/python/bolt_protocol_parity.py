#!/usr/bin/env python3
"""Compare the answers to sequences of single Bolt messages."""

import sys

from bolt_messages import (
    BEGIN, COMMIT, DISCARD, PULL, RESET, ROLLBACK, RUN, Connection,
)

NAMES = {
    BEGIN: "BEGIN", COMMIT: "COMMIT", DISCARD: "DISCARD", PULL: "PULL",
    RESET: "RESET", ROLLBACK: "ROLLBACK", RUN: "RUN",
}
FIVE = "UNWIND range(1, 5) AS x RETURN x"


def run(query=FIVE, **metadata):
    return RUN, query, {}, metadata


def pull(n=-1, **metadata):
    return PULL, {"n": n, **metadata}


def discard(n=-1, **metadata):
    return DISCARD, {"n": n, **metadata}


OWN = "own bookmark"
begin, commit, rollback, reset = (BEGIN, {}), (COMMIT,), (ROLLBACK,), (RESET,)

FLOWS = [
    # After a failure, messages are ignored until RESET.
    [run("RETUR 1"), pull(), run("RETURN 1"), reset, run("RETURN 1"), pull()],
    [begin, run("RETUR 1"), pull(), commit, rollback, reset, begin, commit],
    [begin, run("CREATE (:Parity)"), pull(), run("RETUR 1"), commit, reset,
     run("MATCH (n:Parity) RETURN count(n)"), pull()],
    [run("RETUR 1"), reset, reset, run("RETURN 1"), pull()],
    # A message that the state does not allow closes the connection.
    [pull(1), reset],
    [discard(1), reset],
    [commit, reset],
    [rollback, reset],
    [begin, begin, reset],
    [begin, reset, commit, reset],
    [begin, commit, rollback],
    [run("RETURN 1"), pull(), pull(), reset],
    [run(), run(), reset],
    [run(), begin, reset],
    [run(), commit, reset],
    [run(), rollback, reset],
    [run(), reset, pull(), reset],
    [begin, run(), commit, pull(1), reset],
    [begin, run(), rollback, pull(1), reset],
    # PULL and DISCARD ask for a number of records.
    [run(), pull(2), pull(2), pull(2), pull(1)],
    [run(), pull(4), pull(1)],
    [run(), pull(5)],
    [run("UNWIND [] AS x RETURN x"), pull(2)],
    [run(), discard(2), pull(2), discard()],
    [run(), discard(9), reset],
    [run(), pull(0), pull(-2), pull(None), pull("1"), pull(1.5), pull(1, qid="a"),
     discard(0), pull(1), pull()],
    [run(), pull(1, qid=-1), pull(1, qid=0), pull(1, qid=None), pull(1, qid=5), pull(1), reset],
    [run(), pull(1), run()],
    # In a transaction, several results can be open.
    [begin, run(), run("UNWIND range(11, 15) AS x RETURN x"), pull(2, qid=0), pull(2),
     pull(2, qid=1), pull(qid=0), run("RETURN 21"), pull(1, qid=1), pull(1), commit],
    [begin, run(), run(), discard(2, qid=0), pull(1, qid=0), pull(1), commit, begin, run(), rollback],
    [begin, run(), run(), pull(), pull(), reset],
    [begin, run(), pull(), pull(qid=0), commit, reset],
    [begin, pull(1), reset],
    # Committed transactions have a bookmark. OWN stands for the last one.
    [run("EXPLAIN RETURN 1"), pull()],
    [run(), discard(), run(bookmarks=[OWN]), pull(), (BEGIN, {"bookmarks": [OWN, OWN]}), commit],
    [run("SHOW USERS", db="system"), discard(), run(bookmarks=[OWN]), pull(), run(bookmarks=[OWN]), pull()],
    [run(bookmarks=[]), pull(), run(bookmarks=None), pull(), run(bookmarks=[None, "FB:"]), pull()],
    [run(bookmarks="x"), run(bookmarks=[1]), run(), pull()],
    [(BEGIN, {"bookmarks": "x"}), (BEGIN, {"bookmarks": [1]}), begin, run(bookmarks=["nonsense"]), commit],
    [run(bookmarks=["nonsense"]), pull(), reset, (BEGIN, {"bookmarks": ["FB:zzz"]}), commit, reset],
    [run(bookmarks=["neo4j:bookmark:v1:tx1"]), reset],
]


def answer(kind, value):
    if kind == "RECORD":
        return f"RECORD {value}"
    if kind == "FAILURE":
        # The text of other errors, such as syntax errors, is not part of the protocol.
        text = value["message"] if ".Request." in value["code"] else ""
        return f"FAILURE {value['code']} {text}".rstrip()
    if kind == "SUCCESS":
        # summary_parity.py compares the other values.
        shown = {key: value[key] for key in ("has_more", "qid") if key in value}
        return f"SUCCESS {shown} {sorted(value)}"
    return kind


def observe(uri, flow):
    connection = Connection(uri)
    lines = []
    own = None
    for tag, *fields in flow:
        sent = [
            {**field, "bookmarks": [own if item == OWN else item for item in field["bookmarks"]]}
            if isinstance(field, dict) and OWN in (field.get("bookmarks") or []) else field
            for field in fields
        ]
        try:
            answers = connection.ask(tag, *sent)
            own = (answers[-1][1] or {}).get("bookmark", own)
        except OSError:
            answers = [("CLOSED", None)]
        lines.append(f"{NAMES[tag]} {fields}: " + ", ".join(answer(*item) for item in answers))
        if answers[-1][0] == "CLOSED":
            break
    connection.close()
    return lines


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: bolt_protocol_parity.py NEO4J_URI GRAFQLITE_URI")
    failed = 0
    for flow in FLOWS:
        neo4j, grafqlite = (observe(uri, flow) for uri in sys.argv[1:])
        if neo4j != grafqlite:
            failed += 1
            print("FAIL")
            for name, lines in (("Neo4j", neo4j), ("GrafQLite", grafqlite)):
                print(f"  {name}")
                for line in lines:
                    print(f"    {line}")
    print(f"Bolt protocol parity: {len(FLOWS) - failed}/{len(FLOWS)} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
