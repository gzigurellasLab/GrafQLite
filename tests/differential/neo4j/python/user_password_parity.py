#!/usr/bin/env python3
"""Compare the password clauses of CREATE USER, ALTER USER, and ALTER CURRENT USER."""

import sys

from neo4j import GraphDatabase
from neo4j.exceptions import Neo4jError

USER = "password_parity"
FIRST = "password00"

# (command, parameters, password that should log in afterwards or None)
ALTER = [
    ("SET PASSWORD CHANGE REQUIRED", {}, None),
    ("SET PASSWORD CHANGE NOT REQUIRED", {}, FIRST),
    ("IF EXISTS SET PASSWORD CHANGE REQUIRED", {}, None),
    ("SET PASSWORD 'password01'", {}, "password01"),
    ("SET PLAINTEXT PASSWORD 'password01'", {}, "password01"),
    ('SET PASSWORD "password01"', {}, "password01"),
    ("SET PASSWORD 'password01' CHANGE REQUIRED", {}, None),
    ("SET PASSWORD 'password01' SET PASSWORD CHANGE REQUIRED", {}, None),
    ("SET PASSWORD CHANGE NOT REQUIRED SET PASSWORD 'password01'", {}, "password01"),
    ("SET PASSWORD $p", {"p": "password01"}, "password01"),
    ("SET PASSWORD $p", {}, FIRST),
    ("SET PASSWORD $p", {"p": None}, FIRST),
    ("SET PASSWORD $p", {"p": 12345678}, FIRST),
    ("SET PASSWORD $p", {"p": "short"}, FIRST),
    ("SET PASSWORD 'short'", {}, FIRST),
    ("SET PASSWORD 'ééééé'", {}, FIRST),
    ("SET PASSWORD ''", {}, FIRST),
    ("SET PASSWORD 'password00'", {}, FIRST),
    (r"SET PASSWORD 'pass\'word1'", {}, "pass'word1"),
    (r"SET PASSWORD 'pass\\word1'", {}, r"pass\word1"),
    (r"SET PASSWORD 'pass\qword1'", {}, r"pass\qword1"),
    ("SET PASSWORD \"pass'word1\"", {}, "pass'word1"),
    ("SET PASSWORD 'pass {,} word'", {}, "pass {,} word"),
    ("SET PASSWORD password01", {}, FIRST),
    ("SET PASSWORD CHANGE", {}, FIRST),
    ("CHANGE REQUIRED", {}, FIRST),
    ("SET PASSWORD 'password01' SET PASSWORD 'password02'", {}, FIRST),
    ("SET PASSWORD 'password01' CHANGE REQUIRED SET PASSWORD CHANGE REQUIRED", {}, FIRST),
    ("SET AUTH 'native' {SET PASSWORD 'password01'}", {}, "password01"),
    ("SET AUTH PROVIDER 'native' {SET PLAINTEXT PASSWORD $p}", {"p": "password01"}, "password01"),
    ("SET AUTH 'native' {SET PASSWORD CHANGE NOT REQUIRED SET PASSWORD 'password01'}", {}, "password01"),
    ("SET AUTH 'native' {SET PASSWORD CHANGE REQUIRED}", {}, None),
    ("SET AUTH 'native' {SET PASSWORD 'password01' CHANGE NOT REQUIRED}", {}, FIRST),
    ("SET AUTH 'native' {SET PASSWORD 'short'}", {}, FIRST),
    ("SET AUTH 'native' {}", {}, FIRST),
    ("SET AUTH 'native' {SET PASSWORD 'password01'} SET PASSWORD 'password02'", {}, FIRST),
    ("", {}, FIRST),
]
CREATE = [
    ("SET PASSWORD 'password01' CHANGE NOT REQUIRED", {}, "password01"),
    ("SET PASSWORD 'password01'", {}, None),
    ("SET PASSWORD $p SET PASSWORD CHANGE NOT REQUIRED", {"p": "password01"}, "password01"),
    ("SET PASSWORD CHANGE NOT REQUIRED SET PLAINTEXT PASSWORD \"password01\"", {}, "password01"),
    ("SET AUTH PROVIDER 'native' {SET PASSWORD $p SET PASSWORD CHANGE NOT REQUIRED}", {"p": "password01"}, "password01"),
    ("SET AUTH 'native' {SET PASSWORD $p CHANGE NOT REQUIRED}", {"p": "password01"}, None),
    ("SET AUTH 'native' {SET PASSWORD CHANGE NOT REQUIRED}", {}, None),
    ("SET PASSWORD CHANGE REQUIRED", {}, None),
    ("CHANGE REQUIRED SET PASSWORD 'password01'", {}, None),
    ("SET PASSWORD $p", {}, None),
    ("SET PASSWORD 'short'", {}, None),
    ("SET PASSWORD ''", {}, None),
    ("", {}, None),
]
OTHER = [
    ("CREATE USER password_parity SET PASSWORD 'short'", {}),
    ("CREATE USER password_parity SET PASSWORD 'password01'", {}),
    ("CREATE USER password_parity IF NOT EXISTS SET PASSWORD 'short'", {}),
    ("CREATE OR REPLACE USER password_parity SET PASSWORD 'short'", {}),
    ("ALTER USER password_missing SET PASSWORD 'short'", {}),
    ("ALTER USER password_missing SET PASSWORD 'password01'", {}),
    ("ALTER USER password_missing SET PASSWORD CHANGE REQUIRED", {}),
    ("ALTER USER password_missing IF EXISTS SET PASSWORD 'short'", {}),
]
CURRENT = [
    ("FROM 'password00' TO 'password01'", {}, "password01"),
    ("FROM $old TO $new", {"old": FIRST, "new": "password01"}, "password01"),
    ('FROM "password00" TO $new', {"new": "password01"}, "password01"),
    ("FROM 'password00' TO $new", {}, FIRST),
    ("FROM 'password00' TO 'short'", {}, FIRST),
    ("FROM 'password00' TO ''", {}, FIRST),
    ("FROM 'password00' TO 'password00'", {}, FIRST),
    ("FROM 'wrong' TO 'password01'", {}, FIRST),
]


def execute(session, query, parameters=None):
    try:
        session.run(query, parameters or {}).consume()
        return "ok"
    except Neo4jError as error:
        return error.code


def login(uri, password):
    try:
        with GraphDatabase.driver(uri, auth=(USER, password)) as driver:
            driver.execute_query("RETURN 1")
        return "logged in"
    except Neo4jError as error:
        return error.code


def observe(uri):
    observed = {}
    with GraphDatabase.driver(uri, auth=("neo4j", "password")) as driver:
        with driver.session(database="system") as session:

            def reset():
                session.run(f"DROP USER {USER} IF EXISTS").consume()

            def create():
                reset()
                session.run(
                    f"CREATE USER {USER} SET PASSWORD '{FIRST}' CHANGE NOT REQUIRED"
                ).consume()

            def change_required():
                record = session.run(
                    "SHOW USERS YIELD user, passwordChangeRequired AS required"
                    f" WHERE user = '{USER}' RETURN required"
                ).single()
                return record and record["required"]

            for command, prepare, cases in (
                (f"ALTER USER {USER} ", create, ALTER),
                (f"CREATE USER {USER} ", reset, CREATE),
            ):
                for clauses, parameters, password in cases:
                    prepare()
                    result = execute(session, command + clauses, parameters)
                    observed[f"{command}{clauses} {parameters}"] = (
                        result,
                        change_required(),
                        password and login(uri, password),
                    )
            for query, parameters in OTHER:
                create()
                observed[query] = execute(session, query, parameters)
            for clauses, parameters, password in CURRENT:
                create()
                command = f"ALTER CURRENT USER SET PASSWORD {clauses}"
                with GraphDatabase.driver(uri, auth=(USER, FIRST)) as own:
                    with own.session(database="system") as own_session:
                        result = execute(own_session, command, parameters)
                observed[f"{command} {parameters}"] = (result, login(uri, password))
            reset()
    return observed


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: user_password_parity.py NEO4J_URI GRAFQLITE_URI")
    neo4j, grafqlite = observe(sys.argv[1]), observe(sys.argv[2])
    failed = 0
    for command, expected in neo4j.items():
        if grafqlite[command] != expected:
            failed += 1
            print(f"FAIL {command}\n  Neo4j:     {expected}\n  GrafQLite: {grafqlite[command]}")
    print(f"user password parity: {len(neo4j) - failed}/{len(neo4j)} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
