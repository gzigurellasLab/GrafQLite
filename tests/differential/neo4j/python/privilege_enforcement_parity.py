#!/usr/bin/env python3
"""Compare Enterprise GRANT/DENY enforcement over direct Bolt sessions."""

from __future__ import annotations

import argparse
import re
import sys
import uuid
from typing import Any

from neo4j import GraphDatabase


def consume(driver: Any, database: str, statement: str, parameters: dict[str, Any] | None = None):
    with driver.session(database=database) as session:
        result = session.run(statement, parameters or {})
        return [tuple(record.values()) for record in result]


def admin(driver: Any, database: str, statement: str) -> None:
    consume(driver, database, statement)


def execute_result(driver: Any, database: str, statement: str, parameters: dict[str, Any]):
    try:
        return True, consume(driver, database, statement, parameters), None
    except Exception as exc:
        return False, None, (
            getattr(exc, "code", None),
            str(exc),
            getattr(exc, "gql_status", None),
        )


def normalize_deallocation_error(result: Any, server_id: str):
    if result[2] is None:
        return result
    code, message, gql_status = result[2]
    message = message.replace(server_id, "<server>")

    def normalize_database_list(_match: re.Match[str]) -> str:
        # The error reports every database currently placed on the server.
        # That inventory is deployment state, not the behavior under test:
        # unrelated databases can exist on Neo4j and not in the disposable
        # GrafQLite catalog (or vice versa). The assertions below still check
        # the error class, GQL status, and single-primary explanation.
        return "Can't move databases with only one primary: [<database inventory>]"

    message = re.sub(
        r"Can't move databases with only one primary: \[([^\]]*)\]",
        normalize_database_list,
        message,
        flags=re.IGNORECASE,
    )
    return (result[0], None, (code, message, gql_status))


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument("--neo4j-database", default="neo4j")
    parser.add_argument("--gql-database", default="gql")
    parser.add_argument("--neo4j-user", default="neo4j")
    parser.add_argument("--neo4j-password", default="password")
    parser.add_argument("--gql-user", default="neo4j")
    parser.add_argument("--gql-password", default="password")
    args = parser.parse_args()

    neo = GraphDatabase.driver(args.neo4j, auth=(args.neo4j_user, args.neo4j_password))
    gql = GraphDatabase.driver(args.gql, auth=(args.gql_user, args.gql_password))
    suffix = uuid.uuid4().hex[:10]
    role, user, label = f"parity_role_{suffix}", f"parity_user_{suffix}", f"ParityNode{suffix}"
    credential_role = f"parity_credential_role_{suffix}"
    credential_user = f"parity_credential_user_{suffix}"
    credential_password = f"Parity-{uuid.uuid4().hex}-A1!"
    case_sensitive_label = f"ParityCaseSensitive{suffix}"
    case_distinct_label = case_sensitive_label.lower()
    case_relationship_node_label = f"ParityCaseRelationshipNode{suffix}"
    case_sensitive_relationship = f"ParityCaseRelationship{suffix}"
    case_distinct_relationship = case_sensitive_relationship.lower()
    case_sensitive_property = f"parityCaseProperty{suffix}"
    case_distinct_property = case_sensitive_property.upper()
    path_start_label = f"ParityScopedTraversal{suffix}"
    procedure_output_label = f"ParityProcedureOutput{suffix}"
    procedure_output_index = f"parity_procedure_output_{suffix}"
    tx_set_label = f"ParityTransactionalSet{suffix}"
    tx_new_label = f"ParityTransactionalNewLabel{suffix}"
    tx_merge_label = f"ParityTransactionalMerge{suffix}"
    tx_merge_relationship_type = f"ParityTransactionalMergeRel{suffix}"
    conditional_then_label = f"ParityConditionalThen{suffix}"
    conditional_else_label = f"ParityConditionalElse{suffix}"
    fresh_scoped_label = f"ParityFreshScopedLabel{suffix}"
    fresh_set_label = f"ParityFreshSetLabel{suffix}"
    tx_label_privilege_label = f"ParityTransactionalLabel{suffix}"
    tx_delete_label = f"ParityTransactionalDelete{suffix}"
    read_relationship_type = f"ParityReadType{suffix}"
    create_label, delete_label = f"ParityCreate{suffix}", f"ParityDelete{suffix}"
    set_remove_label = f"ParitySetRemove{suffix}"
    new_property = f"ParityProperty{suffix}"
    map_property_token = f"ParityMapProperty{suffix}"
    dynamic_property_token = f"ParityDynamicProperty{suffix}"
    wildcard_property_token = f"ParityWildcardProperty{suffix}"
    new_relationship_type, new_relationship_property = f"ParityType{suffix}", f"ParityRelProperty{suffix}"
    merge_property = f"ParityMergeProperty{suffix}"
    tx_role, tx_user = f"parity_tx_role_{suffix}", f"parity_tx_user_{suffix}"
    fresh_composite, standard_target = f"parity-composite-{suffix}", f"parity-standard-{suffix}"
    lifecycle_target = f"parity-lifecycle-{suffix}"
    lifecycle_other_target = f"parity-lifecycle-other-{suffix}"
    standard_absent_target = f"parity-standard-absent-{suffix}"
    standard_replace_target = f"parity-standard-existing-{suffix}"
    unique_constraint_name = f"parity_unique_{suffix}"
    unique_constraint_label = f"ParityUnique{suffix}"
    privilege_constraint_names = [
        unique_constraint_name,
        f"parity_node_key_{suffix}",
        f"parity_node_exists_{suffix}",
        f"parity_node_type_{suffix}",
        f"parity_rel_unique_{suffix}",
        f"parity_rel_key_{suffix}",
        f"parity_rel_exists_{suffix}",
        f"parity_rel_type_{suffix}",
    ]
    aggregate_constraint_name = f"parity_all_database_unique_{suffix}"
    aggregate_constraint_label = f"ParityAllDatabase{suffix}"
    aggregate_denied_constraint_name = f"parity_all_database_denied_unique_{suffix}"
    aggregate_denied_constraint_label = f"ParityAllDatabaseDenied{suffix}"
    aggregate_index_name = f"parity_all_database_index_{suffix}"
    aggregate_index_label = f"ParityAllDatabaseIndex{suffix}"
    aggregate_database_target = f"parity-all-database-create-{suffix}"
    alias_name = f"parity-alias-{suffix}"
    alias_replace_name = f"parity-alias-replace-{suffix}"
    created_user = f"parity_created_user_{suffix}"
    created_role = f"parity_created_role_{suffix}"
    renamed_role = f"parity_renamed_role_{suffix}"
    replace_role = f"parity_replace_role_{suffix}"
    replace_user = f"parity_replace_user_{suffix}"
    tagged_user = f"parity_tagged_user_{suffix}"
    drop_user = f"parity_drop_user_{suffix}"
    rename_user = f"parity_rename_user_{suffix}"
    renamed_user = f"parity_renamed_user_{suffix}"
    managed_role = f"parity_managed_role_{suffix}"
    password = f"Parity-{uuid.uuid4().hex}-A1!"
    tx_password = f"Parity-{uuid.uuid4().hex}-A1!"
    managed_user_password = f"Parity-{uuid.uuid4().hex}-A1!"
    impersonation_role = f"parity_impersonation_role_{suffix}"
    impersonation_user = f"parity_impersonation_user_{suffix}"
    impersonation_target_role = f"parity_impersonation_target_role_{suffix}"
    impersonation_target = f"parity_impersonation_target_{suffix}"
    impersonation_password = f"Parity-{uuid.uuid4().hex}-A1!"
    impersonation_target_password = f"Parity-{uuid.uuid4().hex}-A1!"
    neo_owner = gql_owner = None
    owner_sessions: list[Any] = []
    prepared: list[tuple[Any, str, str, str]] = []
    failure = None
    try:
        neo.verify_connectivity()
        gql.verify_connectivity()
        for driver, admin_db, data_db in (
            (neo, "system", args.neo4j_database),
            (gql, args.gql_database, args.gql_database),
        ):
            prepared.append((driver, admin_db, data_db, ""))
            admin(driver, admin_db, f"CREATE ROLE `{role}`")
            admin(driver, admin_db, f"CREATE USER `{user}` SET PASSWORD '{password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"CREATE ROLE `{credential_role}`")
            admin(driver, admin_db, f"CREATE USER `{credential_user}` SET PASSWORD '{credential_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{credential_role}`")
            admin(driver, admin_db, f"GRANT ROLE `{credential_role}` TO `{credential_user}`")
            admin(driver, admin_db, f"CREATE ROLE `{impersonation_role}`")
            admin(driver, admin_db, f"CREATE USER `{impersonation_user}` SET PASSWORD '{impersonation_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"GRANT USER MANAGEMENT ON DBMS TO `{impersonation_role}`")
            # Bolt impersonation is checked after database access for the
            # authenticated principal. Keep that prerequisite separate from
            # USER MANAGEMENT and the later selector-scoped IMPERSONATE grant.
            admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{impersonation_role}`")
            admin(driver, admin_db, f"GRANT ROLE `{impersonation_role}` TO `{impersonation_user}`")
            admin(driver, admin_db, f"CREATE ROLE `{impersonation_target_role}`")
            admin(driver, admin_db, f"CREATE USER `{impersonation_target}` SET PASSWORD '{impersonation_target_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{impersonation_target_role}`")
            admin(driver, admin_db, f"GRANT ROLE `{impersonation_target_role}` TO `{impersonation_target}`")
            admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{role}`")
            admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * FOR (n:`{label}`) WHERE n.classification = 'public' TO `{role}`")
            admin(driver, admin_db, f"GRANT READ {{name, runId, classification}} ON GRAPH * NODES `{label}` TO `{role}`")
            admin(driver, admin_db, f"DENY READ {{secret}} ON GRAPH * NODES `{label}` TO `{role}`")
            admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * RELATIONSHIPS `{read_relationship_type}` TO `{role}`")
            admin(driver, admin_db, f"GRANT READ {{visible}} ON GRAPH * RELATIONSHIPS `{read_relationship_type}` TO `{role}`")
            admin(driver, admin_db, f"DENY READ {{secret}} ON GRAPH * RELATIONSHIPS `{read_relationship_type}` TO `{role}`")
            admin(driver, admin_db, f"GRANT ROLE `{role}` TO `{user}`")
            consume(
                driver,
                data_db,
                f"CREATE (n:`{label}` {{runId: $runId, name: 'Ada', secret: 'private', classification: 'public'}}), "
                f"(:`{label}` {{runId: $runId, name: 'Lin', secret: 'classified', classification: 'private'}})",
                {"runId": suffix},
            )
            consume(
                driver,
                data_db,
                f"CREATE (:{path_start_label} {{runId: $runId, name: 'start'}}), "
                f"(:{path_start_label} {{runId: $runId, name: 'other'}})",
                {"runId": suffix},
            )
            consume(driver, data_db, f"CREATE (:`{procedure_output_label}` {{title: 'Ada procedure privilege'}})")
            consume(
                driver,
                data_db,
                f"CREATE FULLTEXT INDEX `{procedure_output_index}` FOR (n:`{procedure_output_label}`) ON EACH [n.title]",
            )
            consume(driver, data_db, "CALL db.index.fulltext.awaitEventuallyConsistentIndexRefresh()")
            procedure_hits = consume(
                driver,
                data_db,
                "CALL db.index.fulltext.queryNodes($index, 'Ada') YIELD node RETURN node.title",
                {"index": procedure_output_index},
            )
            if len(procedure_hits) != 1 or procedure_hits[0] != ("Ada procedure privilege",):
                raise AssertionError(f"full-text procedure fixture did not return its node: {procedure_hits!r}")
            consume(
                driver,
                data_db,
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"CREATE (n)-[:`{read_relationship_type}` {{visible: 'public', secret: 'private'}}]->(n)",
                {"runId": suffix},
            )
            consume(driver, data_db, f"CREATE (n:`{delete_label}`)")
            consume(driver, data_db, f"CREATE (:{set_remove_label})")
            consume(driver, data_db, "CALL db.createLabel($name)", {"name": tx_label_privilege_label})
            consume(
                driver,
                data_db,
                f"CREATE (:`{conditional_then_label}`), (:`{conditional_else_label}`)",
            )
            consume(
                driver,
                data_db,
                f"CREATE (:{tx_set_label} {{batchKey: 1, txValue: 0}}), "
                f"(:{tx_set_label} {{batchKey: 2, txValue: 0}})",
            )
            consume(
                driver,
                data_db,
                f"CREATE (n:`{tx_merge_label}` {{batchKey: 0, txValue: 0}}) "
                f"-[:`{tx_merge_relationship_type}` {{relKey: 0, relValue: 0}}]->(n)",
            )
            consume(
                driver,
                data_db,
                f"CREATE (:{tx_delete_label} {{batchKey: 1}}), (:{tx_delete_label} {{batchKey: 2}})",
            )

        neo_user = GraphDatabase.driver(args.neo4j, auth=(user, password))
        gql_user = GraphDatabase.driver(args.gql, auth=(user, password))

        neo_credential_user = GraphDatabase.driver(args.neo4j, auth=(credential_user, credential_password))
        gql_credential_user = GraphDatabase.driver(args.gql, auth=(credential_user, credential_password))
        credential_query = (
            "SHOW USERS AS COMMANDS YIELD user, command "
            "WHERE user = $target RETURN command"
        )

        def check_credential_command_export(name: str, want: bool) -> None:
            expected = execute_result(neo_credential_user, args.neo4j_database, credential_query, {"target": credential_user})
            actual = execute_result(gql_credential_user, args.gql_database, credential_query, {"target": credential_user})
            if expected[0] != want or actual[0] != want:
                raise AssertionError(
                    f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}"
                )
            if not want:
                if expected[2][0] != actual[2][0] or expected[2][2] != actual[2][2]:
                    raise AssertionError(f"{name}: denial differs; Neo4j={expected[2]!r}; GrafQLite={actual[2]!r}")
            else:
                for engine, outcome in (("Neo4j", expected), ("GrafQLite", actual)):
                    rows = outcome[1]
                    if len(rows) != 1 or len(rows[0]) != 1:
                        raise AssertionError(
                            f"{name}: {engine} returned {len(rows)} rows with an unexpected command shape"
                        )
                    command = rows[0][0]
                    if not isinstance(command, str) or credential_user not in command or "ENCRYPTED PASSWORD" not in command:
                        raise AssertionError(f"{name}: {engine} omitted the selected encrypted credential command")
            print(f"PASS {name}")

        try:
            # Credential export is intentionally denied until both independent
            # DBMS privileges are present. Never print or compare password hashes.
            check_credential_command_export("SHOW USERS AS COMMANDS requires SHOW USER and SHOW USER CREDENTIALS", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SHOW USER ON DBMS TO `{credential_role}`")
            check_credential_command_export("SHOW USER alone does not expose credential commands", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SHOW USER CREDENTIALS ON DBMS TO `{credential_role}`")
            check_credential_command_export("both credential-export privileges reveal only the selected command", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SHOW USER CREDENTIALS ON DBMS TO `{credential_role}`")
            check_credential_command_export("DENY SHOW USER CREDENTIALS overrides both grants", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SHOW USER CREDENTIALS ON DBMS FROM `{credential_role}`")
            check_credential_command_export("REVOKE DENY restores credential-command visibility", True)
        finally:
            neo_credential_user.close()
            gql_credential_user.close()

        def impersonated_current_user(driver: Any, database: str, target: str):
            try:
                with driver.session(database=database, impersonated_user=target) as session:
                    record = session.run("SHOW CURRENT USER YIELD user RETURN user").single()
                    return True, record["user"], None
            except Exception as exc:
                return False, None, (getattr(exc, "code", None), getattr(exc, "gql_status", None))

        neo_impersonator = GraphDatabase.driver(args.neo4j, auth=(impersonation_user, impersonation_password))
        gql_impersonator = GraphDatabase.driver(args.gql, auth=(impersonation_user, impersonation_password))
        try:
            user_management_controls = (
                consume(neo_impersonator, args.neo4j_database, "SHOW USERS YIELD user WHERE user = $target RETURN user", {"target": impersonation_target}),
                consume(gql_impersonator, args.gql_database, "SHOW USERS YIELD user WHERE user = $target RETURN user", {"target": impersonation_target}),
            )
            if user_management_controls != ([(impersonation_target,)], [(impersonation_target,)]):
                raise AssertionError(f"USER MANAGEMENT positive control failed: {user_management_controls!r}")
            denied_impersonation = (
                impersonated_current_user(neo_impersonator, args.neo4j_database, impersonation_target),
                impersonated_current_user(gql_impersonator, args.gql_database, impersonation_target),
            )
            if any(result[0] for result in denied_impersonation) or denied_impersonation[0][2] != denied_impersonation[1][2]:
                raise AssertionError(f"USER MANAGEMENT must deny Bolt IMPERSONATE with matching error class: {denied_impersonation!r}")
            print("PASS USER MANAGEMENT does not imply Bolt IMPERSONATE")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT IMPERSONATE ({impersonation_target}) ON DBMS TO `{impersonation_role}`")
            for engine, driver, database in (
                ("Neo4j", neo_impersonator, args.neo4j_database),
                ("GrafQLite", gql_impersonator, args.gql_database),
            ):
                result = impersonated_current_user(driver, database, impersonation_target)
                if result != (True, impersonation_target, None):
                    raise AssertionError(f"{engine} explicit selector-scoped IMPERSONATE result: {result!r}")
            print("PASS explicit selector-scoped IMPERSONATE grant authorizes Bolt delegation")
        finally:
            neo_impersonator.close()
            gql_impersonator.close()

        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"CREATE USER `{replace_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"CREATE USER `{drop_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"CREATE USER `{rename_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"CREATE ROLE `{managed_role}`")
            admin(driver, admin_db, f"CREATE ROLE `{replace_role}`")

        def compare_user_admin(name: str, statement: str, want: bool, gql_statement: str | None = None) -> None:
            expected = execute_result(neo_user, "system", statement, {})
            actual = execute_result(gql_user, args.gql_database, gql_statement or statement, {})
            if expected[0] != want or actual[0] != want:
                raise AssertionError(f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}")
            if not want and expected[2][0] != actual[2][0]:
                raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
            print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

        def compare_role_admin(name: str, statement: str, want: bool) -> None:
            expected = execute_result(neo_user, "system", statement, {})
            actual = execute_result(gql_user, args.gql_database, statement, {})
            if expected[0] != want or actual[0] != want:
                raise AssertionError(f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}")
            if not want and expected[2][0] != actual[2][0]:
                raise AssertionError(f"{name}: Neo4j error={expected!r}; GrafQLite error={actual!r}")
            print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

        create_role_statement = f"CREATE ROLE `{created_role}`"
        compare_role_admin("CREATE ROLE requires CREATE ROLE", create_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT CREATE ROLE ON DBMS TO `{role}`")
        compare_role_admin("CREATE ROLE with CREATE ROLE", create_role_statement, True)

        replace_role_statement = f"CREATE OR REPLACE ROLE `{replace_role}`"
        compare_role_admin("CREATE OR REPLACE ROLE requires DROP ROLE", replace_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT DROP ROLE ON DBMS TO `{role}`")
        compare_role_admin("CREATE OR REPLACE ROLE with CREATE ROLE and DROP ROLE", replace_role_statement, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT DROP ROLE ON DBMS FROM `{role}`")

        rename_role_statement = f"RENAME ROLE `{created_role}` TO `{renamed_role}`"
        compare_role_admin("RENAME ROLE requires RENAME ROLE", rename_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT RENAME ROLE ON DBMS TO `{role}`")
        compare_role_admin("RENAME ROLE with RENAME ROLE", rename_role_statement, True)

        drop_role_statement = f"DROP ROLE `{renamed_role}`"
        compare_role_admin("DROP ROLE requires DROP ROLE", drop_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT DROP ROLE ON DBMS TO `{role}`")
        compare_role_admin("DROP ROLE with DROP ROLE", drop_role_statement, True)

        create_user_statement = f"CREATE USER `{created_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED"
        compare_user_admin("CREATE USER requires CREATE USER", create_user_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT CREATE USER ON DBMS TO `{role}`")
        compare_user_admin("CREATE USER with CREATE USER", create_user_statement, True)

        replace_user_statement = f"CREATE OR REPLACE USER `{replace_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED"
        compare_user_admin("CREATE OR REPLACE USER requires DROP USER", replace_user_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT DROP USER ON DBMS TO `{role}`")
        compare_user_admin("CREATE OR REPLACE USER with CREATE USER and DROP USER", replace_user_statement, True)

        tagged_user_statement = f"CREATE USER `{tagged_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED SET TAGS ['parity']"
        compare_user_admin("CREATE USER SET TAGS requires SET USER METADATA", tagged_user_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT SET USER METADATA ON DBMS TO `{role}`")
        compare_user_admin("CREATE USER SET TAGS with SET USER METADATA", tagged_user_statement, True)

        alter_user_tags = f"ALTER USER `{tagged_user}` ADD TAGS ['altered']"
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"DENY ALTER USER ON DBMS TO `{role}`")
        compare_user_admin("ALTER USER tags require only SET USER METADATA on the tested Neo4j runtime", alter_user_tags, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE DENY ALTER USER ON DBMS FROM `{role}`")
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"DENY SET USER METADATA ON DBMS TO `{role}`")
        compare_user_admin("DENY SET USER METADATA blocks ALTER USER tags", alter_user_tags, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE DENY SET USER METADATA ON DBMS FROM `{role}`")
            admin(driver, admin_db, f"REVOKE GRANT ALTER USER ON DBMS FROM `{role}`")

        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            for action in ("CREATE USER", "DROP USER", "SET USER METADATA"):
                admin(driver, admin_db, f"REVOKE GRANT {action} ON DBMS FROM `{role}`")

        password_statement = f"ALTER USER `{replace_user}` SET PASSWORD '{managed_user_password}' CHANGE NOT REQUIRED"
        compare_user_admin("ALTER USER password requires SET PASSWORDS", password_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT SET PASSWORDS ON DBMS TO `{role}`")
        compare_user_admin("ALTER USER rejects unchanged password with SET PASSWORDS", password_statement, False)
        rotated_password = f"Parity-{uuid.uuid4().hex}-B2!"
        rotated_password_statement = f"ALTER USER `{replace_user}` SET PASSWORD '{rotated_password}' CHANGE NOT REQUIRED"
        compare_user_admin("ALTER USER rotates to a different password with SET PASSWORDS", rotated_password_statement, True)

        status_statement = f"ALTER USER `{replace_user}` SET STATUS SUSPENDED"
        compare_user_admin("ALTER USER status requires SET USER STATUS", status_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT SET USER STATUS ON DBMS TO `{role}`")
        compare_user_admin("ALTER USER status with SET USER STATUS", status_statement, True)

        home_statement = f"ALTER USER `{replace_user}` SET HOME DATABASE `{args.neo4j_database}`"
        gql_home_statement = f"ALTER USER `{replace_user}` SET HOME DATABASE `{args.gql_database}`"
        compare_user_admin("ALTER USER home database requires SET USER HOME DATABASE", home_statement, False, gql_home_statement)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT SET USER HOME DATABASE ON DBMS TO `{role}`")
        compare_user_admin("ALTER USER home database with SET USER HOME DATABASE", home_statement, True, gql_home_statement)

        combined_status_tags = f"ALTER USER `{replace_user}` SET STATUS ACTIVE SET TAGS ['combined']"
        compare_user_admin(
            "ALTER USER combined status and tags needs SET USER METADATA in addition to status",
            combined_status_tags,
            False,
        )
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT SET USER METADATA ON DBMS TO `{role}`")
        compare_user_admin("ALTER USER combined status and tags with both privileges", combined_status_tags, True)

        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            for action in ("SET PASSWORDS", "SET USER STATUS", "SET USER HOME DATABASE", "SET USER METADATA"):
                admin(driver, admin_db, f"REVOKE GRANT {action} ON DBMS FROM `{role}`")

        grant_role_statement = f"GRANT ROLE `{managed_role}` TO `{replace_user}`"
        compare_user_admin("GRANT ROLE requires ASSIGN ROLE", grant_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT ASSIGN ROLE ON DBMS TO `{role}`")
        compare_user_admin("GRANT ROLE with ASSIGN ROLE", grant_role_statement, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT ASSIGN ROLE ON DBMS FROM `{role}`")
        revoke_role_statement = f"REVOKE ROLE `{managed_role}` FROM `{replace_user}`"
        compare_user_admin("REVOKE ROLE requires REMOVE ROLE", revoke_role_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT REMOVE ROLE ON DBMS TO `{role}`")
        compare_user_admin("REVOKE ROLE with REMOVE ROLE", revoke_role_statement, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT REMOVE ROLE ON DBMS FROM `{role}`")

        delegated_grant = f"GRANT TRAVERSE ON GRAPH * NODES `{label}` TO `{managed_role}`"
        compare_user_admin("GRANT graph privilege requires ASSIGN PRIVILEGE", delegated_grant, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT ASSIGN PRIVILEGE ON DBMS TO `{role}`")
        compare_user_admin("GRANT graph privilege with ASSIGN PRIVILEGE", delegated_grant, True)

        delegated_revoke = f"REVOKE GRANT TRAVERSE ON GRAPH * NODES `{label}` FROM `{managed_role}`"
        compare_user_admin("REVOKE graph privilege requires REMOVE PRIVILEGE", delegated_revoke, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT REMOVE PRIVILEGE ON DBMS TO `{role}`")
        compare_user_admin("REVOKE graph privilege with REMOVE PRIVILEGE", delegated_revoke, True)

        delegated_deny = f"DENY READ {{secret}} ON GRAPH * NODES `{label}` TO `{managed_role}`"
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT ASSIGN PRIVILEGE ON DBMS FROM `{role}`")
        compare_user_admin("DENY graph privilege requires ASSIGN PRIVILEGE", delegated_deny, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT ASSIGN PRIVILEGE ON DBMS TO `{role}`")
        compare_user_admin("DENY graph privilege with ASSIGN PRIVILEGE", delegated_deny, True)
        delegated_deny_revoke = (
            f"REVOKE DENY READ {{secret}} ON GRAPH * NODES `{label}` FROM `{managed_role}`"
        )
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT REMOVE PRIVILEGE ON DBMS FROM `{role}`")
        compare_user_admin("REVOKE DENY requires REMOVE PRIVILEGE", delegated_deny_revoke, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT REMOVE PRIVILEGE ON DBMS TO `{role}`")
        compare_user_admin("REVOKE DENY with REMOVE PRIVILEGE", delegated_deny_revoke, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT ASSIGN PRIVILEGE ON DBMS FROM `{role}`")
            admin(driver, admin_db, f"REVOKE GRANT REMOVE PRIVILEGE ON DBMS FROM `{role}`")

        drop_user_statement = f"DROP USER `{drop_user}`"
        compare_user_admin("DROP USER requires DROP USER", drop_user_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT DROP USER ON DBMS TO `{role}`")
        compare_user_admin("DROP USER with DROP USER", drop_user_statement, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT DROP USER ON DBMS FROM `{role}`")

        rename_user_statement = f"RENAME USER `{rename_user}` TO `{renamed_user}`"
        compare_user_admin("RENAME USER requires RENAME USER", rename_user_statement, False)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"GRANT RENAME USER ON DBMS TO `{role}`")
        compare_user_admin("RENAME USER with RENAME USER", rename_user_statement, True)
        for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
            admin(driver, admin_db, f"REVOKE GRANT RENAME USER ON DBMS FROM `{role}`")

        for driver, admin_db, data_db in (
            (neo, "system", args.neo4j_database),
            (gql, args.gql_database, args.gql_database),
        ):
            admin(driver, admin_db, f"CREATE ROLE `{tx_role}`")
            admin(driver, admin_db, f"CREATE USER `{tx_user}` SET PASSWORD '{tx_password}' CHANGE NOT REQUIRED")
            admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{data_db}` TO `{tx_role}`")
            admin(driver, admin_db, f"GRANT ROLE `{tx_role}` TO `{tx_user}`")
        neo_owner = GraphDatabase.driver(args.neo4j, auth=(tx_user, tx_password))
        gql_owner = GraphDatabase.driver(args.gql, auth=(tx_user, tx_password))
        try:
            # Keep an explicitly opened transaction alive while the observer's
            # database-and-username selectors are compared over Bolt.
            owner_sessions.extend((
                neo_owner.session(database=args.neo4j_database),
                gql_owner.session(database=args.gql_database),
            ))
            for session in owner_sessions:
                transaction = session.begin_transaction()
                transaction.run("RETURN 4242 AS active_transaction").consume()

            def visible_owner_transactions(observer: Any, database: str, owner: str) -> list[tuple[str, str]]:
                rows = consume(
                    observer,
                    database,
                    "SHOW TRANSACTIONS YIELD username, database RETURN username, database",
                )
                return sorted((username, db_name) for username, db_name in rows if username == owner)

            for observer, admin_db, data_db in (
                (neo_user, args.neo4j_database, args.neo4j_database),
                (gql_user, args.gql_database, args.gql_database),
            ):
                if visible_owner_transactions(observer, admin_db, tx_user):
                    raise AssertionError("transaction owner was visible without SHOW TRANSACTION")
                admin_db_name = "system" if observer is neo_user else args.gql_database
                admin(
                    neo if observer is neo_user else gql,
                    admin_db_name,
                    f"GRANT SHOW TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{role}`",
                )
            neo_visible = visible_owner_transactions(neo_user, args.neo4j_database, tx_user)
            gql_visible = visible_owner_transactions(gql_user, args.gql_database, tx_user)
            neo_expected_owner = [(tx_user, args.neo4j_database)]
            gql_expected_owner = [(tx_user, args.gql_database)]
            if neo_visible != neo_expected_owner or gql_visible != gql_expected_owner:
                raise AssertionError(f"username-scoped SHOW TRANSACTION: Neo4j={neo_visible!r}; GrafQLite={gql_visible!r}")
            print("PASS database-and-username-scoped SHOW TRANSACTION grant exposes only its matching owner")

            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"DENY SHOW TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{role}`")
            denied_neo = visible_owner_transactions(neo_user, args.neo4j_database, tx_user)
            denied_gql = visible_owner_transactions(gql_user, args.gql_database, tx_user)
            if denied_neo or denied_gql:
                raise AssertionError(f"DENY SHOW TRANSACTION failed: Neo4j={denied_neo!r}; GrafQLite={denied_gql!r}")
            print("PASS DENY SHOW TRANSACTION overrides a database-and-username-scoped grant")
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE DENY SHOW TRANSACTION ({tx_user}) ON DATABASE `{data_db}` FROM `{role}`")

            transaction_ids = {}
            for engine, observer, data_db in (
                ("Neo4j", neo_user, args.neo4j_database),
                ("GrafQLite", gql_user, args.gql_database),
            ):
                rows = consume(
                    observer,
                    data_db,
                    "SHOW TRANSACTIONS YIELD transactionId, username, database RETURN transactionId, username, database",
                )
                matches = [row[0] for row in rows if row[1] == tx_user and row[2] == data_db]
                if len(matches) != 1:
                    raise AssertionError(f"{engine} expected one matching transaction ID, got {matches!r}")
                transaction_ids[engine] = matches[0]

            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT TERMINATE TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{role}`")
                admin(driver, admin_db, f"DENY TERMINATE TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{role}`")
            denied_termination = (
                execute_result(neo_user, args.neo4j_database, "TERMINATE TRANSACTION $id", {"id": transaction_ids["Neo4j"]}),
                execute_result(gql_user, args.gql_database, "TERMINATE TRANSACTION $id", {"id": transaction_ids["GrafQLite"]}),
            )
            if (
                any(not result[0] or len(result[1]) != 1 for result in denied_termination)
                or any(result[1][0][1:] != (None, "Transaction not found.") for result in denied_termination)
            ):
                raise AssertionError(f"DENY TERMINATE TRANSACTION parity: {denied_termination!r}")
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE DENY TERMINATE TRANSACTION ({tx_user}) ON DATABASE `{data_db}` FROM `{role}`")
            terminated = (
                execute_result(neo_user, args.neo4j_database, "TERMINATE TRANSACTION $id", {"id": transaction_ids["Neo4j"]}),
                execute_result(gql_user, args.gql_database, "TERMINATE TRANSACTION $id", {"id": transaction_ids["GrafQLite"]}),
            )
            if any(not result[0] for result in terminated):
                raise AssertionError(f"scoped TERMINATE TRANSACTION grant failed: {terminated!r}")
            print("PASS scoped TERMINATE TRANSACTION grant and DENY precedence over Bolt")

            for session in owner_sessions:
                session.close()
            owner_sessions.clear()
            self_sessions = (
                neo_owner.session(database=args.neo4j_database),
                gql_owner.session(database=args.gql_database),
            )
            self_transaction_query = f"RETURN 5150 AS self_owned_{suffix}"
            for session in self_sessions:
                transaction = session.begin_transaction()
                transaction.run(self_transaction_query).consume()
                owner_sessions.append(session)

            self_transaction_ids = {}
            for engine, owner_driver, database in (
                ("Neo4j", neo_owner, args.neo4j_database),
                ("GrafQLite", gql_owner, args.gql_database),
            ):
                own_transactions = consume(
                    owner_driver,
                    database,
                    "SHOW TRANSACTIONS YIELD transactionId, username, currentQuery "
                    "RETURN transactionId, username, currentQuery",
                )
                expected_query = None if engine == "Neo4j" else self_transaction_query
                own_ids = [row[0] for row in own_transactions if row[1] == tx_user and row[2] == expected_query]
                if len(own_ids) != 1:
                    raise AssertionError(f"{engine} own SHOW TRANSACTION before DENY returned {own_ids!r}; rows={own_transactions!r}")
                self_transaction_ids[engine] = own_ids[0]

            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"DENY SHOW TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{tx_role}`")
                admin(driver, admin_db, f"DENY TERMINATE TRANSACTION ({tx_user}) ON DATABASE `{data_db}` TO `{tx_role}`")
            for engine, owner_driver, database in (
                ("Neo4j", neo_owner, args.neo4j_database),
                ("GrafQLite", gql_owner, args.gql_database),
            ):
                own_transactions = consume(
                    owner_driver,
                    database,
                    "SHOW TRANSACTIONS YIELD transactionId, username, currentQuery "
                    "RETURN transactionId, username, currentQuery",
                )
                expected_query = None if engine == "Neo4j" else self_transaction_query
                visible_ids = [row[0] for row in own_transactions if row[1] == tx_user and row[2] == expected_query]
                if visible_ids != [self_transaction_ids[engine]]:
                    raise AssertionError(f"{engine} own SHOW TRANSACTION under selector DENY: {visible_ids!r}")

            self_termination = (
                execute_result(neo_owner, args.neo4j_database, "TERMINATE TRANSACTION $id", {"id": self_transaction_ids["Neo4j"]}),
                execute_result(gql_owner, args.gql_database, "TERMINATE TRANSACTION $id", {"id": self_transaction_ids["GrafQLite"]}),
            )
            if any(not result[0] or len(result[1]) != 1 or result[1][0][2] != "Transaction terminated." for result in self_termination):
                raise AssertionError(f"own transaction visibility/termination under selector DENY: {self_termination!r}")
            print("PASS users can SHOW and TERMINATE their own transaction despite selector DENY")

            setting_query = "SHOW SETTINGS $setting YIELD name RETURN name"
            setting_params = {"setting": "db.checkpoint"}
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SHOW SETTING db.* ON DBMS TO `{role}`")

            def compare_setting_visibility(name: str, expected_names: list[tuple[str, ...]]) -> None:
                expected = execute_result(neo_user, args.neo4j_database, setting_query, setting_params)
                actual = execute_result(gql_user, args.gql_database, setting_query, setting_params)
                want = (True, expected_names, None)
                if expected != want or actual != expected:
                    raise AssertionError(f"{name}: expected={want!r}; Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {name}: {expected[1]}")

            compare_setting_visibility("SHOW SETTING glob grant exposes matching setting", [("db.checkpoint",)])
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SHOW SETTING db.checkpoint ON DBMS TO `{role}`")
            compare_setting_visibility("specific DENY masks a setting under a granted glob", [])
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SHOW SETTING db.checkpoint ON DBMS FROM `{role}`")
            compare_setting_visibility("REVOKE DENY restores glob-authorized setting", [("db.checkpoint",)])

            admin_procedure = "CALL dbms.listConfig() YIELD name RETURN name LIMIT 1"

            def compare_admin_procedure(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, admin_procedure, {})
                actual = execute_result(gql_user, args.gql_database, admin_procedure, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want_success and expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[2][0] if not want_success else 'success'}")

            compare_admin_procedure("admin procedure denied without EXECUTE ADMIN PROCEDURES", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT EXECUTE ADMIN PROCEDURES ON DBMS TO `{role}`")
            compare_admin_procedure("admin procedure allowed by EXECUTE ADMIN PROCEDURES", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE ADMIN PROCEDURES ON DBMS TO `{role}`")
            compare_admin_procedure("DENY EXECUTE ADMIN PROCEDURES overrides grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE ADMIN PROCEDURES ON DBMS FROM `{role}`")
            compare_admin_procedure("REVOKE DENY restores admin procedure execution", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT EXECUTE ADMIN PROCEDURES ON DBMS FROM `{role}`")

            specific_procedure = "dbms.listConfig"

            def compare_specific_procedure(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, admin_procedure, {})
                actual = execute_result(gql_user, args.gql_database, admin_procedure, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want_success and expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[2][0] if not want_success else 'success'}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT EXECUTE PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("name-specific EXECUTE PROCEDURE alone cannot elevate an admin procedure", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("paired name-specific EXECUTE and EXECUTE BOOSTED authorize admin procedure", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("name-specific DENY EXECUTE BOOSTED overrides paired grants", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
            compare_specific_procedure("REVOKE DENY restores paired name-specific execution", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("name-specific DENY EXECUTE overrides both paired grants", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
            compare_specific_procedure("REVOKE DENY EXECUTE restores paired name-specific execution", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT EXECUTE PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"GRANT EXECUTE PROCEDURE dbms.list* ON DBMS TO `{role}`")
                admin(driver, admin_db, f"GRANT EXECUTE BOOSTED PROCEDURE dbms.list* ON DBMS TO `{role}`")
            compare_specific_procedure("name-glob EXECUTE and EXECUTE BOOSTED grants authorize matching procedure", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("exact DENY EXECUTE overrides name-glob grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"DENY EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS TO `{role}`")
            compare_specific_procedure("exact DENY EXECUTE BOOSTED overrides name-glob grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE BOOSTED PROCEDURE {specific_procedure} ON DBMS FROM `{role}`")
            compare_specific_procedure("REVOKE exact DENY restores name-glob procedure grants", True)

            ordinary_procedure = "CALL db.ping() YIELD success RETURN success"

            def compare_ordinary_procedure(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, ordinary_procedure, {})
                actual = execute_result(gql_user, args.gql_database, ordinary_procedure, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(True,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT EXECUTE PROCEDURE db.ping ON DBMS TO `{role}`")
            compare_ordinary_procedure("name-specific EXECUTE PROCEDURE permits ordinary procedure", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE PROCEDURE db.ping ON DBMS TO `{role}`")
            compare_ordinary_procedure("name-specific DENY EXECUTE PROCEDURE blocks ordinary procedure", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE PROCEDURE db.ping ON DBMS FROM `{role}`")
            compare_ordinary_procedure("REVOKE DENY restores ordinary procedure execution", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY EXECUTE PROCEDURE db.ping ON DBMS TO `{role}`")
            compare_ordinary_procedure("ordinary procedure DENY overrides name-specific grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY EXECUTE PROCEDURE db.ping ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT EXECUTE PROCEDURE db.ping ON DBMS FROM `{role}`")

            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{case_sensitive_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{case_relationship_node_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * RELATIONSHIPS `{case_sensitive_relationship}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{{case_sensitive_property}}} ON GRAPH * RELATIONSHIPS `{case_sensitive_relationship}` TO `{role}`")
                consume(
                    driver,
                    data_db,
                    f"CREATE (n:`{case_sensitive_label}` {{runId: $runId}})",
                    {"runId": suffix},
                )
                consume(
                    driver,
                    data_db,
                    f"CREATE (n:`{case_distinct_label}` {{runId: $runId}})",
                    {"runId": suffix},
                )
                consume(
                    driver,
                    data_db,
                    f"CREATE (:`{case_relationship_node_label}`)-[:`{case_sensitive_relationship}` {{{case_sensitive_property}: 'visible', {case_distinct_property}: 'case-distinct'}}]->(:`{case_relationship_node_label}`), "
                    f"(:`{case_relationship_node_label}`)-[:`{case_distinct_relationship}` {{{case_sensitive_property}: 'hidden'}}]->(:`{case_relationship_node_label}`)",
                )

            case_sensitive_query = f"MATCH (n:`{case_sensitive_label}`) RETURN count(n)"
            case_distinct_query = f"MATCH (n:`{case_distinct_label}`) RETURN count(n)"
            expected_case_sensitive = execute_result(neo_user, args.neo4j_database, case_sensitive_query, {})
            actual_case_sensitive = execute_result(gql_user, args.gql_database, case_sensitive_query, {})
            if expected_case_sensitive != (True, [(1,)], None) or actual_case_sensitive != expected_case_sensitive:
                raise AssertionError(
                    f"case-sensitive graph selector grant: Neo4j={expected_case_sensitive!r}; "
                    f"GrafQLite={actual_case_sensitive!r}"
                )
            expected_case_distinct = execute_result(neo_user, args.neo4j_database, case_distinct_query, {})
            actual_case_distinct = execute_result(gql_user, args.gql_database, case_distinct_query, {})
            if expected_case_distinct != (True, [(0,)], None) or actual_case_distinct != expected_case_distinct:
                raise AssertionError(
                    f"case-distinct graph selector must hide its node without rejecting the query: "
                    f"Neo4j={expected_case_distinct!r}; "
                    f"GrafQLite={actual_case_distinct!r}"
                )
            print("PASS graph traversal privilege selectors preserve label case")

            exact_relationship_query = f"MATCH ()-[r:`{case_sensitive_relationship}`]->() RETURN count(r)"
            distinct_relationship_query = f"MATCH ()-[r:`{case_distinct_relationship}`]->() RETURN count(r)"
            for description, statement, wanted in (
                ("exact relationship-type selector", exact_relationship_query, (True, [(1,)], None)),
                ("case-distinct relationship-type selector", distinct_relationship_query, (True, [(0,)], None)),
            ):
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected != wanted or actual != expected:
                    raise AssertionError(f"{description}: expected={wanted!r}; Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {description}: {expected[1]}")

            exact_property_query = (
                f"MATCH ()-[r:`{case_sensitive_relationship}`]->() RETURN r.`{case_sensitive_property}`"
            )
            distinct_property_query = (
                f"MATCH ()-[r:`{case_sensitive_relationship}`]->() RETURN r.`{case_distinct_property}`"
            )
            expected_exact_property = execute_result(neo_user, args.neo4j_database, exact_property_query, {})
            actual_exact_property = execute_result(gql_user, args.gql_database, exact_property_query, {})
            if expected_exact_property != (True, [("visible",)], None) or actual_exact_property != expected_exact_property:
                raise AssertionError(
                    f"exact relationship-property selector: Neo4j={expected_exact_property!r}; "
                    f"GrafQLite={actual_exact_property!r}"
                )
            expected_distinct_property = execute_result(neo_user, args.neo4j_database, distinct_property_query, {})
            actual_distinct_property = execute_result(gql_user, args.gql_database, distinct_property_query, {})
            if actual_distinct_property != expected_distinct_property:
                raise AssertionError(
                    f"case-distinct relationship-property selector: Neo4j={expected_distinct_property!r}; "
                    f"GrafQLite={actual_distinct_property!r}"
                )
            print(f"PASS relationship property selectors preserve property-key case: {expected_distinct_property!r}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT READ {{runId}} ON GRAPH * NODES `{case_sensitive_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT SET PROPERTY {{{case_sensitive_property}}} ON GRAPH * NODES `{case_sensitive_label}` TO `{role}`")

            exact_node_property_write = (
                f"MATCH (n:`{case_sensitive_label}` {{runId: $runId}}) "
                f"SET n.`{case_sensitive_property}` = 'updated' RETURN count(n)"
            )
            distinct_node_property_write = (
                f"MATCH (n:`{case_sensitive_label}` {{runId: $runId}}) "
                f"SET n.`{case_distinct_property}` = 'updated' RETURN count(n)"
            )

            def compare_node_property_write(name: str, statement: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, statement, {"runId": suffix})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_node_property_write("exact graph property grant authorizes SET", exact_node_property_write, True)
            compare_node_property_write("case-distinct graph property grant does not authorize SET", distinct_node_property_write, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{{case_distinct_property}}} ON GRAPH * NODES `{case_sensitive_label}` TO `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT SET PROPERTY {{{case_sensitive_property}}} ON GRAPH * NODES `{case_sensitive_label}` FROM `{role}`")
            compare_node_property_write("case-distinct SET grant survives revoking exact property grant", distinct_node_property_write, True)
            compare_node_property_write("revoked exact SET grant no longer authorizes its property", exact_node_property_write, False)

            cases = (
                (
                    "allowed selected property",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN n.name",
                    True,
                    [("Ada",)],
                ),
                (
                    "property-based TRAVERSE grant filters private node",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN n.name ORDER BY n.name",
                    True,
                    [("Ada",)],
                ),
                (
                    "property-based TRAVERSE predicate hides private node",
                    f"MATCH (n:`{label}`) WHERE n.classification = 'private' RETURN n.name",
                    True,
                    [],
                ),
                (
                    "denied selected property",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN n.secret",
                    True,
                    [(None,)],
                ),
                (
                    "denied property equality predicate",
                    f"MATCH (n:`{label}` {{runId: $runId}}) WHERE n.secret = 'private' RETURN n.name",
                    True,
                    [],
                ),
                (
                    "denied property null predicate",
                    f"MATCH (n:`{label}` {{runId: $runId}}) WHERE n.secret IS NULL RETURN n.name",
                    True,
                    [("Ada",)],
                ),
                (
                    "denied property aggregation",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN count(n.secret)",
                    True,
                    [(0,)],
                ),
                (
                    "denied property collection",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN collect(n.secret)",
                    True,
                    [([],)],
                ),
                (
                    "denied property map projection and ordering",
                    f"MATCH (n:`{label}` {{runId: $runId}}) RETURN n{{.name, .secret}} AS projected ORDER BY n.secret",
                    True,
                    [({"name": "Ada", "secret": None},)],
                ),
            )
            for name, statement, expected_ok, expected_rows in cases:
                expected = execute_result(neo_user, args.neo4j_database, statement, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, statement, {"runId": suffix})
                if expected[0] != expected_ok or actual[0] != expected_ok:
                    raise AssertionError(f"{name}: expected success={expected_ok}; Neo4j={expected!r}; GrafQLite={actual!r}")
                if expected_ok:
                    if expected[1] != expected_rows or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if expected_ok else expected[2][0]}")

            property_introspection_cases = (
                (
                    "node keys()/properties() honor property selectors",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "RETURN keys(n), properties(n)",
                    {"classification", "name", "runId"},
                    {"classification": "public", "name": "Ada", "runId": suffix},
                ),
            )
            for name, statement, expected_keys, expected_properties in property_introspection_cases:
                expected = execute_result(neo_user, args.neo4j_database, statement, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, statement, {"runId": suffix})
                if not expected[0] or not actual[0] or len(expected[1]) != 1 or len(actual[1]) != 1:
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                for engine, result in (("Neo4j", expected), ("GrafQLite", actual)):
                    keys, properties = result[1][0]
                    if set(keys) != expected_keys or properties != expected_properties:
                        raise AssertionError(
                            f"{name}: {engine} exposed keys={keys!r}, properties={properties!r}; "
                            f"expected keys={sorted(expected_keys)!r}, properties={expected_properties!r}"
                        )
                print(f"PASS {name}: {sorted(expected_keys)}")

            relationship_read_cases = (
                (
                    "relationship selector exposes the granted property",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}})-[r:`{read_relationship_type}`]->(n) RETURN r.visible",
                    [("public",)],
                ),
                (
                    "relationship property DENY masks a selected value",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}})-[r:`{read_relationship_type}`]->(n) RETURN r.secret",
                    [(None,)],
                ),
                (
                    "relationship property DENY filters equality predicates",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}})-[r:`{read_relationship_type}`]->(n) WHERE r.secret = 'private' RETURN r.visible",
                    [],
                ),
            )
            for name, statement, expected_rows in relationship_read_cases:
                expected = execute_result(neo_user, args.neo4j_database, statement, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, statement, {"runId": suffix})
                if expected != (True, expected_rows, None) or actual != expected:
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {name}: {actual[1]}")

            relationship_introspection = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"-[r:`{read_relationship_type}`]->(n) RETURN keys(r), properties(r)"
            )
            expected = execute_result(neo_user, args.neo4j_database, relationship_introspection, {"runId": suffix})
            actual = execute_result(gql_user, args.gql_database, relationship_introspection, {"runId": suffix})
            expected_properties = {"visible": "public"}
            if not expected[0] or not actual[0] or len(expected[1]) != 1 or len(actual[1]) != 1:
                raise AssertionError(f"relationship keys()/properties() authorization: Neo4j={expected!r}; GrafQLite={actual!r}")
            for engine, result in (("Neo4j", expected), ("GrafQLite", actual)):
                keys, properties = result[1][0]
                if set(keys) != set(expected_properties) or properties != expected_properties:
                    raise AssertionError(
                        f"relationship keys()/properties() authorization: {engine} exposed "
                        f"keys={keys!r}, properties={properties!r}; expected {expected_properties!r}"
                    )
            print("PASS relationship keys()/properties() honor type/property selectors: ['visible']")

            nested_property_cases = (
                (
                    "node properties() remain filtered inside aggregation and comprehension",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "RETURN collect(properties(n)), [item IN [n] | properties(item)]",
                    {"classification": "public", "name": "Ada", "runId": suffix},
                ),
                (
                    "relationship properties() remain filtered inside aggregation and comprehension",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    f"-[r:`{read_relationship_type}`]->(n) "
                    "RETURN collect(properties(r)), [item IN [r] | properties(item)]",
                    {"visible": "public"},
                ),
            )
            for name, statement, visible_properties in nested_property_cases:
                expected_rows = [([visible_properties], [visible_properties])]
                expected = execute_result(neo_user, args.neo4j_database, statement, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, statement, {"runId": suffix})
                if expected != (True, expected_rows, None) or actual != expected:
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {name}: {expected_rows}")

            relationship_property_write = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}})-[r:`{read_relationship_type}`]->(n) "
                "SET r.visible = 'changed' RETURN count(r)"
            )

            def compare_relationship_property_write(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, relationship_property_write, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, relationship_property_write, {"runId": suffix})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success and (expected[1] != [(1,)] or actual[1] != expected[1]):
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                if not want_success and expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j={expected[2]!r}; GrafQLite={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_relationship_property_write("relationship SET PROPERTY denied without a grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{visible}} ON GRAPH * RELATIONSHIPS `{read_relationship_type}` TO `{role}`")
            compare_relationship_property_write("relationship SET PROPERTY with an exact type/property grant", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET PROPERTY {{visible}} ON GRAPH * RELATIONSHIPS `{read_relationship_type}` TO `{role}`")
            compare_relationship_property_write("relationship SET PROPERTY DENY overrides grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{visible}} ON GRAPH * RELATIONSHIPS `{read_relationship_type}` FROM `{role}`")
            compare_relationship_property_write("relationship SET PROPERTY after REVOKE DENY", True)

            procedure_entity_write = (
                "CALL db.index.fulltext.queryNodes($index, 'Ada') YIELD node AS hit "
                "SET hit.reviewed = true"
            )
            procedure_entity_params = {"index": procedure_output_index}
            for driver, admin_db, property_token_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT EXECUTE PROCEDURE db.index.fulltext.queryNodes ON DBMS TO `{role}`")
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES * TO `{role}`")
                admin(
                    driver,
                    admin_db,
                    f"GRANT READ {{title}} ON GRAPH * NODES `{procedure_output_label}` TO `{role}`",
                )
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{property_token_db}` TO `{role}`")
                admin(
                    driver,
                    admin_db,
                    f"GRANT SET PROPERTY {{*}} ON GRAPH * NODES * TO `{role}`",
                )

            def compare_procedure_entity_write(name: str, statement: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, procedure_entity_params)
                actual = execute_result(gql_user, args.gql_database, statement, procedure_entity_params)
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}")
                if want_success:
                    if expected[1] != [] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0] or expected[2][2] != actual[2][2]:
                    raise AssertionError(f"{name}: denial differs; Neo4j={expected[2]!r}; GrafQLite={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_procedure_entity_write("procedure NODE output with wildcard SET grant", procedure_entity_write, True)
            persisted_reviewed = (
                execute_result(neo, args.neo4j_database, f"MATCH (n:`{procedure_output_label}`) RETURN n.reviewed", {}),
                execute_result(gql, args.gql_database, f"MATCH (n:`{procedure_output_label}`) RETURN n.reviewed", {}),
            )
            if any(result != (True, [(True,)], None) for result in persisted_reviewed):
                raise AssertionError(f"granted procedure-output write did not persist: {persisted_reviewed!r}")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(
                    driver,
                    admin_db,
                    f"REVOKE GRANT SET PROPERTY {{*}} ON GRAPH * NODES * FROM `{role}`",
                )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(
                    driver,
                    admin_db,
                    f"DENY SET PROPERTY {{reviewed}} ON GRAPH * NODES * TO `{role}`",
                )
            denied_procedure_write = procedure_entity_write.replace("true", "false")
            compare_procedure_entity_write("DENY blocks a typed procedure-output write", denied_procedure_write, False)
            persisted_reviewed = (
                execute_result(neo, args.neo4j_database, f"MATCH (n:`{procedure_output_label}`) RETURN n.reviewed", {}),
                execute_result(gql, args.gql_database, f"MATCH (n:`{procedure_output_label}`) RETURN n.reviewed", {}),
            )
            if any(result != (True, [(True,)], None) for result in persisted_reviewed):
                raise AssertionError(f"denied procedure-output write changed persisted state: {persisted_reviewed!r}")
            for driver, admin_db, property_token_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(
                    driver,
                    admin_db,
                    f"REVOKE DENY SET PROPERTY {{reviewed}} ON GRAPH * NODES * FROM `{role}`",
                )
                admin(
                    driver,
                    admin_db,
                    f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{property_token_db}` FROM `{role}`",
                )
                admin(
                    driver,
                    admin_db,
                    f"REVOKE GRANT EXECUTE PROCEDURE db.index.fulltext.queryNodes ON DBMS FROM `{role}`",
                )
                admin(driver, admin_db, f"REVOKE GRANT TRAVERSE ON GRAPH * NODES * FROM `{role}`")
                admin(
                    driver,
                    admin_db,
                    f"REVOKE GRANT READ {{title}} ON GRAPH * NODES `{procedure_output_label}` FROM `{role}`",
                )

            property_write = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                "SET n.classification = 'public' RETURN count(n) AS changed"
            )

            def compare_property_write(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, property_write, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, property_write, {"runId": suffix})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_property_write("SET PROPERTY denied without a matching grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{classification}} ON GRAPH * NODES `{label}` TO `{role}`")
            compare_property_write("SET PROPERTY succeeds with its property-scoped grant", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET PROPERTY {{classification}} ON GRAPH * NODES `{label}` TO `{role}`")
            compare_property_write("DENY SET PROPERTY overrides the matching grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{classification}} ON GRAPH * NODES `{label}` FROM `{role}`")
            compare_property_write("REVOKE DENY restores the property-scoped grant", True)

            def compare_graph_write(
                name: str,
                statement: str,
                want_success: bool,
                parameters: dict[str, Any] | None = None,
            ) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, parameters or {})
                actual = execute_result(gql_user, args.gql_database, statement, parameters or {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success and expected[1] != actual[1]:
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                if not want_success and expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            selector_alias_parameters = {"runId": suffix}
            selector_alias_writes = (
                (
                    "coalesce entity alias retains its scoped node selector",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "WITH coalesce(n, null) AS selected "
                    "SET selected.classification = 'public' RETURN count(selected) AS changed",
                ),
                (
                    "CASE entity alias retains its scoped node selector",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "WITH CASE WHEN n.name = 'Ada' THEN n ELSE null END AS selected "
                    "SET selected.classification = 'public' RETURN count(selected) AS changed",
                ),
                (
                    "indexed entity-list alias retains its scoped node selector",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "WITH [n, null] AS candidates WITH candidates[0] AS selected "
                    "SET selected.classification = 'public' RETURN count(selected) AS changed",
                ),
                (
                    "head entity-list alias retains its scoped node selector",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "WITH [n, n] AS candidates WITH head(candidates) AS selected "
                    "SET selected.classification = 'public' RETURN count(selected) AS changed",
                ),
                (
                    "sliced entity-list alias retains its scoped node selector",
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    "WITH [null, n] AS candidates WITH candidates[1..][0] AS selected "
                    "SET selected.classification = 'public' RETURN count(selected) AS changed",
                ),
            )
            for case_name, statement in selector_alias_writes:
                compare_graph_write(case_name, statement, True, selector_alias_parameters)

            parameter_map_merge = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                "SET n += $props RETURN count(n) AS changed"
            )
            compare_graph_write(
                "SET += parameter map honors an exact SET PROPERTY grant",
                parameter_map_merge,
                True,
                {"runId": suffix, "props": {"classification": "public"}},
            )
            compare_graph_write(
                "SET += parameter map denies an ungranted key",
                parameter_map_merge,
                False,
                {"runId": suffix, "props": {"classification": "must-not-commit", "private": "secret"}},
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) RETURN n.classification",
                    {"runId": suffix},
                )
                if rows != [("public",)]:
                    raise AssertionError(
                        f"denied parameter-map SET += partially changed data in {database}: {rows!r}"
                    )

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{{map_property_token}}} ON GRAPH * NODES `{label}` TO `{role}`")
            new_property_map = {"runId": suffix, "props": {map_property_token: "map-value"}}
            compare_graph_write(
                "SET += new parameter-map key also requires CREATE NEW PROPERTY NAME",
                parameter_map_merge,
                False,
                new_property_map,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "SET += exact selector remains inactive until its property token exists",
                parameter_map_merge,
                False,
                new_property_map,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                consume(driver, data_db, "CALL db.createProperty($name)", {"name": map_property_token})
            compare_graph_write(
                "SET += new parameter-map key succeeds with graph and database grants",
                parameter_map_merge,
                True,
                new_property_map,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` FROM `{role}`")

            fresh_property_write = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"SET n.`{wildcard_property_token}` = 'wildcard-value' RETURN count(n) AS changed"
            )
            fresh_property_parameters = {"runId": suffix}
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(
                    driver,
                    admin_db,
                    f"GRANT SET PROPERTY {{{wildcard_property_token}}} ON GRAPH * NODES `{label}` TO `{role}`",
                )
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "fresh SET PROPERTY exact selector remains inactive before its property token exists",
                fresh_property_write,
                False,
                fresh_property_parameters,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{*}} ON GRAPH * NODES `{label}` TO `{role}`")
            compare_graph_write(
                "fresh SET PROPERTY succeeds with wildcard property and matching node selectors",
                fresh_property_write,
                True,
                fresh_property_parameters,
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) RETURN n.`{wildcard_property_token}`",
                    fresh_property_parameters,
                )
                if rows != [("wildcard-value",)]:
                    raise AssertionError(f"fresh SET PROPERTY did not persist in {database}: {rows!r}")
                consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) REMOVE n.`{wildcard_property_token}`",
                    fresh_property_parameters,
                )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT SET PROPERTY {{*}} ON GRAPH * NODES `{label}` FROM `{role}`")
                admin(
                    driver,
                    admin_db,
                    f"REVOKE GRANT SET PROPERTY {{{wildcard_property_token}}} ON GRAPH * NODES `{label}` FROM `{role}`",
                )
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` FROM `{role}`")

            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{{dynamic_property_token}}} ON GRAPH * NODES `{label}` TO `{role}`")
            dynamic_property_write = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                "SET n[$property] = $value RETURN count(n) AS changed"
            )
            dynamic_property_parameters = {
                "runId": suffix,
                "property": dynamic_property_token,
                "value": "dynamic-value",
            }
            compare_graph_write(
                "dynamic SET new property also requires CREATE NEW PROPERTY NAME",
                dynamic_property_write,
                False,
                dynamic_property_parameters,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "dynamic SET exact selector remains inactive until its property token exists",
                dynamic_property_write,
                False,
                dynamic_property_parameters,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                consume(driver, data_db, "CALL db.createProperty($name)", {"name": dynamic_property_token})
            compare_graph_write(
                "dynamic SET new property succeeds with graph and database grants",
                dynamic_property_write,
                True,
                dynamic_property_parameters,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` FROM `{role}`")

            def assert_label_count(name: str, want: int) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (n:`{label}`:`{set_remove_label}` {{runId: $runId, name: 'Ada'}}) "
                        "RETURN count(n)",
                        {"runId": suffix},
                    )
                    if rows != [(want,)]:
                        raise AssertionError(f"{name}: database {database} has {rows!r}, want {want}")

            set_label = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"SET n:`{set_remove_label}` RETURN count(n)"
            )
            compare_graph_write("SET LABEL denied without its action grant", set_label, False, {"runId": suffix})
            assert_label_count("denied SET LABEL changed data", 0)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET LABEL `{set_remove_label}` ON GRAPH * TO `{role}`")
            compare_graph_write("SET LABEL succeeds with its label grant", set_label, True, {"runId": suffix})
            assert_label_count("granted SET LABEL did not update the node", 1)
            # Verify the stored value as an administrator: the tested role
            # intentionally has no READ grant for this property.
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) REMOVE n:`{set_remove_label}`",
                    {"runId": suffix},
                )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET LABEL `{set_remove_label}` ON GRAPH * TO `{role}`")
            compare_graph_write("DENY SET LABEL overrides its grant", set_label, False, {"runId": suffix})
            assert_label_count("denied SET LABEL changed data", 0)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET LABEL `{set_remove_label}` ON GRAPH * FROM `{role}`")
            compare_graph_write("REVOKE DENY restores SET LABEL", set_label, True, {"runId": suffix})

            remove_label = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"REMOVE n:`{set_remove_label}` RETURN count(n)"
            )
            compare_graph_write("REMOVE LABEL requires its own action grant", remove_label, False, {"runId": suffix})
            assert_label_count("denied REMOVE LABEL changed data", 1)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT REMOVE LABEL `{set_remove_label}` ON GRAPH * TO `{role}`")
            compare_graph_write("REMOVE LABEL succeeds with its label grant", remove_label, True, {"runId": suffix})
            assert_label_count("granted REMOVE LABEL did not update the node", 0)
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) SET n:`{set_remove_label}`",
                    {"runId": suffix},
                )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY REMOVE LABEL `{set_remove_label}` ON GRAPH * TO `{role}`")
            compare_graph_write("DENY REMOVE LABEL overrides its grant", remove_label, False, {"runId": suffix})
            assert_label_count("denied REMOVE LABEL changed data", 1)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY REMOVE LABEL `{set_remove_label}` ON GRAPH * FROM `{role}`")
            compare_graph_write("REVOKE DENY restores REMOVE LABEL", remove_label, True, {"runId": suffix})
            assert_label_count("REVOKE DENY did not restore REMOVE LABEL", 0)

            fresh_scoped_create = f"CREATE (:`{fresh_scoped_label}`) RETURN count(*) AS created"
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` TO `{role}`")
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{fresh_scoped_label}` TO `{role}`")
            compare_graph_write(
                "fresh label token requires wildcard graph CREATE even with a label-specific grant",
                fresh_scoped_create,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES * TO `{role}`")
            compare_graph_write(
                "fresh label token succeeds with wildcard graph CREATE and database token grants",
                fresh_scoped_create,
                True,
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(driver, database, f"MATCH (n:`{fresh_scoped_label}`) RETURN count(n)")
                if rows != [(1,)]:
                    raise AssertionError(f"wildcard CREATE did not create the fresh label node in {database}: {rows!r}")
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT CREATE ON GRAPH * NODES * FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT CREATE ON GRAPH * NODES `{fresh_scoped_label}` FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` FROM `{role}`")

            fresh_set_label_query = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"SET n:`{fresh_set_label}` RETURN count(n) AS updated"
            )
            compare_graph_write(
                "fresh SET LABEL requires its graph action grant",
                fresh_set_label_query,
                False,
                {"runId": suffix},
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET LABEL `{fresh_set_label}` ON GRAPH * TO `{role}`")
            compare_graph_write(
                "fresh SET LABEL also requires CREATE NEW NODE LABEL",
                fresh_set_label_query,
                False,
                {"runId": suffix},
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET LABEL * ON GRAPH * TO `{role}`")
            compare_graph_write(
                "fresh SET LABEL requires wildcard graph selector while token is absent",
                fresh_set_label_query,
                False,
                {"runId": suffix},
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "fresh SET LABEL succeeds with graph and database token grants",
                fresh_set_label_query,
                True,
                {"runId": suffix},
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                    f"WHERE n:`{fresh_set_label}` RETURN count(n)",
                    {"runId": suffix},
                )
                if rows != [(1,)]:
                    raise AssertionError(f"fresh SET LABEL did not update the matching node in {database}: {rows!r}")
                consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) REMOVE n:`{fresh_set_label}`",
                    {"runId": suffix},
                )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT SET LABEL `{fresh_set_label}` ON GRAPH * FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT SET LABEL * ON GRAPH * FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` FROM `{role}`")

            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                consume(driver, database, f"CREATE (n:`{create_label}`)")
            create_node = f"CREATE (n:`{create_label}`) RETURN count(n) AS created"
            compare_graph_write("CREATE node denied without a label grant", create_node, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{create_label}` TO `{role}`")
            compare_graph_write("CREATE existing label succeeds with a label-scoped grant", create_node, True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{create_label}` TO `{role}`")
            compare_graph_write("DENY CREATE overrides the label-scoped grant", create_node, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{create_label}` FROM `{role}`")
            compare_graph_write("REVOKE DENY restores label-scoped CREATE", create_node, True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT CREATE ON GRAPH * NODES `{create_label}` FROM `{role}`")

            transactional_new_label = (
                f"UNWIND [1, 2] AS item CALL (item) {{ CREATE (:{tx_new_label}) "
                "RETURN item AS created } IN TRANSACTIONS OF 1 ROW RETURN created ORDER BY created"
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` FROM `{role}`")
            compare_graph_write(
                "CALL IN TRANSACTIONS CREATE new label requires graph CREATE",
                transactional_new_label,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                # A fresh label token is covered by the wildcard selector while
                # Neo4j checks CREATE NEW NODE LABEL. A label-scoped selector
                # only applies after that token exists.
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES * TO `{role}`")
            compare_graph_write(
                "CALL IN TRANSACTIONS CREATE new label also requires its database token grant",
                transactional_new_label,
                False,
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW NODE LABEL ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "CALL IN TRANSACTIONS CREATE new label with both grants",
                transactional_new_label,
                True,
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(driver, database, f"MATCH (n:`{tx_new_label}`) RETURN count(n)")
                if rows != [(2,)]:
                    raise AssertionError(f"transactional new-label CREATE in {database}: {rows!r}; want 2")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{tx_new_label}` TO `{role}`")
            compare_graph_write(
                "DENY CREATE blocks transactional new-label batches",
                transactional_new_label,
                False,
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(driver, database, f"MATCH (n:`{tx_new_label}`) RETURN count(n)")
                if rows != [(2,)]:
                    raise AssertionError(f"denied transactional new-label CREATE mutated {database}: {rows!r}")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{tx_new_label}` FROM `{role}`")
            compare_graph_write(
                "REVOKE DENY restores transactional new-label CREATE",
                transactional_new_label,
                True,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT CREATE ON GRAPH * NODES * FROM `{role}`")

            create_with_new_property = (
                f"CREATE (n:`{label}` {{runId: $runId, classification: 'private', `{new_property}`: 'x'}}) "
                "RETURN count(n) AS created"
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{label}` TO `{role}`")
            create_with_existing_properties = (
                f"CREATE (n:`{label}` {{runId: $runId, classification: 'private'}}) RETURN count(n) AS created"
            )
            insert_with_existing_properties = (
                f"CYPHER 25 INSERT (n:`{label}` {{runId: $runId, classification: 'insert-test'}}) "
                "RETURN count(n) AS created"
            )
            compare_graph_write(
                "CREATE property maps require SET PROPERTY grants",
                create_with_existing_properties,
                False,
                {"runId": suffix},
            )
            compare_graph_write(
                "Cypher 25 INSERT property maps require SET PROPERTY grants",
                insert_with_existing_properties,
                False,
                {"runId": suffix},
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{runId, classification}} ON GRAPH * NODES `{label}` TO `{role}`")
            compare_graph_write(
                "Cypher 25 INSERT succeeds with matching CREATE and SET PROPERTY grants",
                insert_with_existing_properties,
                True,
                {"runId": suffix},
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET PROPERTY {{classification}} ON GRAPH * NODES `{label}` TO `{role}`")
            denied_insert = insert_with_existing_properties.replace("'insert-test'", "'insert-denied-test'")
            compare_graph_write(
                "DENY SET PROPERTY blocks Cypher 25 INSERT property maps",
                denied_insert,
                False,
                {"runId": suffix},
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, classification: 'insert-denied-test'}}) RETURN count(n)",
                    {"runId": suffix},
                )
                if rows != [(0,)]:
                    raise AssertionError(f"denied INSERT changed data in {database}: {rows!r}")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{classification}} ON GRAPH * NODES `{label}` FROM `{role}`")
            compare_graph_write(
                "CREATE with known properties after SET PROPERTY grant",
                create_with_existing_properties,
                True,
                {"runId": suffix},
            )

            transactional_create = (
                f"UNWIND [1, 2] AS item CALL (item) {{ "
                f"CREATE (n:`{label}` {{runId: $runId, classification: 'transactional-test'}}) "
                "RETURN item AS created } IN TRANSACTIONS OF 1 ROW RETURN created ORDER BY created"
            )

            def compare_transactional_create(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, transactional_create, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, transactional_create, {"runId": suffix})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,), (2,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_transactional_create("CALL IN TRANSACTIONS writes after matching graph grants", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{label}` TO `{role}`")
            compare_transactional_create("DENY CREATE is enforced inside transactional subqueries", False)
            for driver, database, expected_count in (
                (neo, args.neo4j_database, 2),
                (gql, args.gql_database, 2),
            ):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, classification: 'transactional-test'}}) RETURN count(n)",
                    {"runId": suffix},
                )
                if rows != [(expected_count,)]:
                    raise AssertionError(
                        f"denied transactional CREATE changed the existing {expected_count}-row baseline "
                        f"in {database}: {rows!r}"
                    )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{label}` FROM `{role}`")
            compare_transactional_create("REVOKE DENY restores transactional graph writes", True)
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, classification: 'transactional-test'}}) RETURN count(n)",
                    {"runId": suffix},
                )
                if rows != [(4,)]:
                    raise AssertionError(f"transactional writes after REVOKE in {database}: {rows!r}")

            transactional_set = (
                f"UNWIND [1, 2] AS item CALL (item) {{ "
                f"MATCH (n:`{tx_set_label}` {{batchKey: item}}) SET n.txValue = item "
                "RETURN n.batchKey AS batchKey } IN TRANSACTIONS OF 1 ROW "
                "RETURN batchKey ORDER BY batchKey"
            )

            def compare_transactional_set(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, transactional_set, {})
                actual = execute_result(gql_user, args.gql_database, transactional_set, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,), (2,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_transactional_set_values(expected_values: list[tuple[int, int]], phase: str) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    values = consume(
                        driver,
                        database,
                        f"MATCH (n:`{tx_set_label}`) RETURN n.batchKey, n.txValue ORDER BY n.batchKey",
                    )
                    if values != expected_values:
                        raise AssertionError(f"{phase} changed transactional SET values in {database}: {values!r}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{tx_set_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{batchKey}} ON GRAPH * NODES `{tx_set_label}` TO `{role}`")
            compare_transactional_set("CALL IN TRANSACTIONS SET PROPERTY requires its graph grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{txValue}} ON GRAPH * NODES `{tx_set_label}` TO `{role}`")
            compare_transactional_set("CALL IN TRANSACTIONS SET PROPERTY succeeds after its graph grant", True)
            assert_transactional_set_values([(1, 1), (2, 2)], "granted transactional SET")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET PROPERTY {{txValue}} ON GRAPH * NODES `{tx_set_label}` TO `{role}`")
                consume(
                    driver,
                    args.neo4j_database if driver is neo else args.gql_database,
                    f"MATCH (n:`{tx_set_label}`) SET n.txValue = 0",
                )
            compare_transactional_set("DENY SET PROPERTY blocks transactional batches", False)
            assert_transactional_set_values([(1, 0), (2, 0)], "denied transactional SET")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{txValue}} ON GRAPH * NODES `{tx_set_label}` FROM `{role}`")
            compare_transactional_set("REVOKE DENY restores transactional SET PROPERTY", True)
            assert_transactional_set_values([(1, 1), (2, 2)], "transactional SET after REVOKE DENY")

            transactional_remove = (
                f"UNWIND [1, 2] AS item CALL (item) {{ "
                f"MATCH (n:`{tx_set_label}` {{batchKey: item}}) REMOVE n.txValue "
                "RETURN n.batchKey AS batchKey } IN TRANSACTIONS OF 1 ROW "
                "RETURN batchKey ORDER BY batchKey"
            )

            def compare_transactional_remove(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, transactional_remove, {})
                actual = execute_result(gql_user, args.gql_database, transactional_remove, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,), (2,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            compare_transactional_remove("CALL IN TRANSACTIONS SET PROPERTY grant also permits REMOVE", True)
            assert_transactional_set_values([(1, None), (2, None)], "granted transactional REMOVE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                consume(
                    driver,
                    args.neo4j_database if driver is neo else args.gql_database,
                    f"MATCH (n:`{tx_set_label}`) SET n.txValue = n.batchKey",
                )
                admin(driver, admin_db, f"DENY SET PROPERTY {{txValue}} ON GRAPH * NODES `{tx_set_label}` TO `{role}`")
            compare_transactional_remove("DENY SET PROPERTY blocks transactional REMOVE batches", False)
            assert_transactional_set_values([(1, 1), (2, 2)], "denied transactional REMOVE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{txValue}} ON GRAPH * NODES `{tx_set_label}` FROM `{role}`")
            compare_transactional_remove("REVOKE DENY restores transactional REMOVE", True)
            assert_transactional_set_values([(1, None), (2, None)], "transactional REMOVE after REVOKE DENY")

            def transactional_label_action(action: str) -> str:
                if action == "SET LABEL":
                    mutation = f"SET n:`{tx_label_privilege_label}`"
                elif action == "REMOVE LABEL":
                    mutation = f"REMOVE n:`{tx_label_privilege_label}`"
                else:
                    raise AssertionError(f"unsupported transactional label action {action!r}")
                return (
                    f"UNWIND [1, 2] AS item CALL (item) {{ "
                    f"MATCH (n:`{tx_set_label}` {{batchKey: item}}) {mutation} "
                    "RETURN n.batchKey AS batchKey } IN TRANSACTIONS OF 1 ROW "
                    "RETURN batchKey ORDER BY batchKey"
                )

            def compare_transactional_label_action(
                name: str,
                action: str,
                want_success: bool,
            ) -> None:
                statement = transactional_label_action(action)
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,), (2,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_transactional_label_count(expected_count: int, phase: str) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    values = consume(
                        driver,
                        database,
                        f"MATCH (n:`{tx_set_label}`:`{tx_label_privilege_label}`) RETURN count(n)",
                    )
                    if values != [(expected_count,)]:
                        raise AssertionError(
                            f"{phase} changed transactional label state in {database}: {values!r}"
                        )

            compare_transactional_label_action(
                "CALL IN TRANSACTIONS SET LABEL requires its action grant", "SET LABEL", False
            )
            assert_transactional_label_count(0, "denied transactional SET LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET LABEL `{tx_label_privilege_label}` ON GRAPH * TO `{role}`")
            compare_transactional_label_action(
                "CALL IN TRANSACTIONS SET LABEL succeeds with its grant", "SET LABEL", True
            )
            assert_transactional_label_count(2, "granted transactional SET LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET LABEL `{tx_label_privilege_label}` ON GRAPH * TO `{role}`")
                consume(
                    driver,
                    args.neo4j_database if driver is neo else args.gql_database,
                    f"MATCH (n:`{tx_set_label}`) REMOVE n:`{tx_label_privilege_label}`",
                )
            compare_transactional_label_action(
                "DENY SET LABEL blocks transactional batches", "SET LABEL", False
            )
            assert_transactional_label_count(0, "denied transactional SET LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET LABEL `{tx_label_privilege_label}` ON GRAPH * FROM `{role}`")
            compare_transactional_label_action(
                "REVOKE DENY restores transactional SET LABEL", "SET LABEL", True
            )
            assert_transactional_label_count(2, "transactional SET LABEL after REVOKE DENY")

            compare_transactional_label_action(
                "CALL IN TRANSACTIONS REMOVE LABEL requires its action grant", "REMOVE LABEL", False
            )
            assert_transactional_label_count(2, "denied transactional REMOVE LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT REMOVE LABEL `{tx_label_privilege_label}` ON GRAPH * TO `{role}`")
            compare_transactional_label_action(
                "CALL IN TRANSACTIONS REMOVE LABEL succeeds with its grant", "REMOVE LABEL", True
            )
            assert_transactional_label_count(0, "granted transactional REMOVE LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                consume(
                    driver,
                    args.neo4j_database if driver is neo else args.gql_database,
                    f"MATCH (n:`{tx_set_label}`) SET n:`{tx_label_privilege_label}`",
                )
                admin(driver, admin_db, f"DENY REMOVE LABEL `{tx_label_privilege_label}` ON GRAPH * TO `{role}`")
            compare_transactional_label_action(
                "DENY REMOVE LABEL blocks transactional batches", "REMOVE LABEL", False
            )
            assert_transactional_label_count(2, "denied transactional REMOVE LABEL")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY REMOVE LABEL `{tx_label_privilege_label}` ON GRAPH * FROM `{role}`")
            compare_transactional_label_action(
                "REVOKE DENY restores transactional REMOVE LABEL", "REMOVE LABEL", True
            )
            assert_transactional_label_count(0, "transactional REMOVE LABEL after REVOKE DENY")

            transactional_delete = (
                f"UNWIND [1, 2] AS item CALL (item) {{ "
                f"MATCH (n:`{tx_delete_label}` {{batchKey: item}}) DELETE n "
                "RETURN item AS batchKey } IN TRANSACTIONS OF 1 ROW "
                "RETURN batchKey ORDER BY batchKey"
            )

            def compare_transactional_delete(name: str, want_success: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, transactional_delete, {})
                actual = execute_result(gql_user, args.gql_database, transactional_delete, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != [(1,), (2,)] or actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_transactional_delete_count(expected_count: int, phase: str) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (n:`{tx_delete_label}`) RETURN count(n)",
                    )
                    if rows != [(expected_count,)]:
                        raise AssertionError(f"{phase} changed delete fixture in {database}: {rows!r}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{tx_delete_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{batchKey}} ON GRAPH * NODES `{tx_delete_label}` TO `{role}`")
            compare_transactional_delete("CALL IN TRANSACTIONS DELETE requires its graph grant", False)
            assert_transactional_delete_count(2, "transactional DELETE without grant")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DELETE ON GRAPH * NODES `{tx_delete_label}` TO `{role}`")
            compare_transactional_delete("CALL IN TRANSACTIONS DELETE succeeds after its graph grant", True)
            assert_transactional_delete_count(0, "granted transactional DELETE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                consume(
                    driver,
                    args.neo4j_database if driver is neo else args.gql_database,
                    f"CREATE (:{tx_delete_label} {{batchKey: 1}}), (:{tx_delete_label} {{batchKey: 2}})",
                )
                admin(driver, admin_db, f"DENY DELETE ON GRAPH * NODES `{tx_delete_label}` TO `{role}`")
            compare_transactional_delete("DENY DELETE blocks transactional batches", False)
            assert_transactional_delete_count(2, "denied transactional DELETE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY DELETE ON GRAPH * NODES `{tx_delete_label}` FROM `{role}`")
            compare_transactional_delete("REVOKE DENY restores transactional DELETE", True)
            assert_transactional_delete_count(0, "transactional DELETE after REVOKE DENY")

            def transactional_merge(keys: tuple[int, int]) -> str:
                return (
                    f"UNWIND [{keys[0]}, {keys[1]}] AS item CALL (item) {{ "
                    f"MERGE (n:`{tx_merge_label}` {{batchKey: item}}) "
                    "ON CREATE SET n.txValue = item "
                    "RETURN n.batchKey AS batchKey "
                    "} IN TRANSACTIONS OF 1 ROW RETURN batchKey ORDER BY batchKey"
                )

            def compare_transactional_merge(
                name: str,
                statement: str,
                want_success: bool,
                expected_rows: list[tuple[int]] | None = None,
            ) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != expected_rows:
                        raise AssertionError(f"{name}: unexpected Neo4j rows {expected[1]!r}")
                    if actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_transactional_merge_rows(expected: list[tuple[int, int]], phase: str) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (n:`{tx_merge_label}`) WHERE n.batchKey > 0 "
                        "RETURN n.batchKey, n.txValue ORDER BY n.batchKey",
                    )
                    if rows != expected:
                        raise AssertionError(f"{phase} produced unexpected MERGE state in {database}: {rows!r}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{batchKey}} ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT SET PROPERTY {{batchKey, txValue}} ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
            compare_transactional_merge(
                "CALL IN TRANSACTIONS MERGE requires CREATE grant",
                transactional_merge((1, 2)),
                False,
            )
            assert_transactional_merge_rows([], "transactional MERGE without CREATE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
            compare_transactional_merge(
                "CALL IN TRANSACTIONS MERGE succeeds with graph grants",
                transactional_merge((1, 2)),
                True,
                [(1,), (2,)],
            )
            assert_transactional_merge_rows([(1, 1), (2, 2)], "granted transactional MERGE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
            compare_transactional_merge(
                "DENY CREATE blocks transactional MERGE batches",
                transactional_merge((3, 4)),
                False,
            )
            assert_transactional_merge_rows([(1, 1), (2, 2)], "denied transactional MERGE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{tx_merge_label}` FROM `{role}`")
            compare_transactional_merge(
                "REVOKE DENY restores transactional MERGE",
                transactional_merge((3, 4)),
                True,
                [(3,), (4,)],
            )
            assert_transactional_merge_rows(
                [(1, 1), (2, 2), (3, 3), (4, 4)],
                "transactional MERGE after REVOKE DENY",
            )

            def transactional_relationship_merge(keys: tuple[int, int]) -> str:
                return (
                    f"UNWIND [{keys[0]}, {keys[1]}] AS item CALL (item) {{ "
                    f"MATCH (n:`{tx_merge_label}` {{batchKey: 0}}) "
                    f"MERGE (n)-[r:`{tx_merge_relationship_type}` {{relKey: item}}]->(n) "
                    "ON CREATE SET r.relValue = item "
                    "RETURN r.relKey AS relKey "
                    "} IN TRANSACTIONS OF 1 ROW RETURN relKey ORDER BY relKey"
                )

            def compare_transactional_relationship_merge(
                name: str,
                statement: str,
                want_success: bool,
                expected_rows: list[tuple[int]] | None = None,
            ) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success:
                    if expected[1] != expected_rows:
                        raise AssertionError(f"{name}: unexpected Neo4j rows {expected[1]!r}")
                    if actual[1] != expected[1]:
                        raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                elif expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_transactional_relationship_merge_rows(
                expected_rows: list[tuple[int, int]], phase: str
            ) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (:{tx_merge_label})-[r:`{tx_merge_relationship_type}`]->() "
                        "WHERE r.relKey > 0 RETURN r.relKey, r.relValue ORDER BY r.relKey",
                    )
                    if rows != expected_rows:
                        raise AssertionError(
                            f"{phase} produced unexpected relationship MERGE state in {database}: {rows!r}"
                        )

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{batchKey}} ON GRAPH * NODES `{tx_merge_label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
                admin(driver, admin_db, f"GRANT READ {{relKey}} ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
                admin(driver, admin_db, f"GRANT SET PROPERTY {{relKey, relValue}} ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
            compare_transactional_relationship_merge(
                "CALL IN TRANSACTIONS relationship MERGE requires CREATE grant",
                transactional_relationship_merge((1, 2)),
                False,
            )
            assert_transactional_relationship_merge_rows([], "relationship MERGE without CREATE")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
            compare_transactional_relationship_merge(
                "CALL IN TRANSACTIONS relationship MERGE succeeds with graph grants",
                transactional_relationship_merge((1, 2)),
                True,
                [(1,), (2,)],
            )
            assert_transactional_relationship_merge_rows(
                [(1, 1), (2, 2)], "granted relationship MERGE"
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET PROPERTY {{relValue}} ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
            compare_transactional_relationship_merge(
                "DENY SET PROPERTY blocks transactional relationship MERGE",
                transactional_relationship_merge((3, 4)),
                False,
            )
            assert_transactional_relationship_merge_rows(
                [(1, 1), (2, 2)], "denied relationship MERGE property write"
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET PROPERTY {{relValue}} ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` FROM `{role}`")
            compare_transactional_relationship_merge(
                "REVOKE DENY restores relationship MERGE property writes",
                transactional_relationship_merge((3, 4)),
                True,
                [(3,), (4,)],
            )
            assert_transactional_relationship_merge_rows(
                [(1, 1), (2, 2), (3, 3), (4, 4)],
                "relationship MERGE after property REVOKE DENY",
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` TO `{role}`")
            compare_transactional_relationship_merge(
                "DENY CREATE blocks transactional relationship MERGE",
                transactional_relationship_merge((5, 6)),
                False,
            )
            assert_transactional_relationship_merge_rows(
                [(1, 1), (2, 2), (3, 3), (4, 4)], "denied relationship MERGE"
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * RELATIONSHIPS `{tx_merge_relationship_type}` FROM `{role}`")
            compare_transactional_relationship_merge(
                "REVOKE DENY restores transactional relationship MERGE",
                transactional_relationship_merge((5, 6)),
                True,
                [(5,), (6,)],
            )
            assert_transactional_relationship_merge_rows(
                [(1, 1), (2, 2), (3, 3), (4, 4), (5, 5), (6, 6)],
                "relationship MERGE after REVOKE DENY",
            )
            conditional_write = (
                "CYPHER 25 WHEN true THEN { "
                f"CREATE (:`{conditional_then_label}`) RETURN 'then' AS branch "
                "} ELSE { "
                f"CREATE (:`{conditional_else_label}`) RETURN 'else' AS branch "
                "}"
            )

            def compare_conditional_write(
                name: str,
                statement: str,
                want_success: bool,
                expected_row: tuple[str],
            ) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want_success or actual[0] != want_success:
                    raise AssertionError(
                        f"{name}: expected success={want_success}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if want_success and (expected[1] != [expected_row] or actual[1] != expected[1]):
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                if not want_success and expected[2][0] != actual[2][0]:
                    raise AssertionError(f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}")
                print(f"PASS {name}: {expected[1] if want_success else expected[2][0]}")

            def assert_conditional_write_state(then_count: int, else_count: int, phase: str) -> None:
                for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (n:`{conditional_then_label}`) RETURN count(n)",
                    )
                    if rows != [(then_count,)]:
                        raise AssertionError(f"{phase}: THEN branch state in {database} is {rows!r}")
                    rows = consume(
                        driver,
                        database,
                        f"MATCH (n:`{conditional_else_label}`) RETURN count(n)",
                    )
                    if rows != [(else_count,)]:
                        raise AssertionError(f"{phase}: ELSE branch state in {database} is {rows!r}")

            compare_conditional_write("conditional CREATE requires the selected THEN grant", conditional_write, False, ("then",))
            assert_conditional_write_state(1, 1, "conditional query without grants")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{conditional_then_label}` TO `{role}`")
            compare_conditional_write("conditional CREATE succeeds with selected THEN grant only", conditional_write, True, ("then",))
            assert_conditional_write_state(2, 1, "conditional query with selected THEN grant")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * NODES `{conditional_else_label}` TO `{role}`")
            compare_conditional_write("conditional CREATE succeeds after both grants", conditional_write, True, ("then",))
            assert_conditional_write_state(3, 1, "conditional query after both grants")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{conditional_else_label}` TO `{role}`")
            compare_conditional_write("DENY on an unselected ELSE branch permits conditional CREATE", conditional_write, True, ("then",))
            assert_conditional_write_state(4, 1, "conditional query after unselected-branch DENY")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{conditional_else_label}` FROM `{role}`")
            compare_conditional_write("REVOKE DENY restores conditional branch execution", conditional_write, True, ("then",))
            assert_conditional_write_state(5, 1, "conditional query after DENY revoke")
            conditional_else_write = conditional_write.replace("WHEN true", "WHEN false")
            compare_conditional_write(
                "conditional CREATE selects ELSE after branch authorization",
                conditional_else_write,
                True,
                ("else",),
            )
            assert_conditional_write_state(5, 2, "conditional ELSE branch after grants")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY CREATE ON GRAPH * NODES `{conditional_then_label}` TO `{role}`")
            compare_conditional_write(
                "DENY on an unselected THEN branch permits conditional CREATE",
                conditional_else_write,
                True,
                ("else",),
            )
            assert_conditional_write_state(5, 3, "conditional query after unselected-THEN DENY")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY CREATE ON GRAPH * NODES `{conditional_then_label}` FROM `{role}`")
            compare_conditional_write(
                "REVOKE DENY restores the selected ELSE branch",
                conditional_else_write,
                True,
                ("else",),
            )
            assert_conditional_write_state(5, 4, "conditional ELSE branch after DENY revoke")
            compare_graph_write(
                "CREATE with a new property name requires its database token privilege",
                create_with_new_property,
                False,
                {"runId": suffix},
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET PROPERTY {{*}} ON GRAPH * NODES `{label}` TO `{role}`")
            compare_graph_write(
                "CREATE with a new property name after token and graph property grants",
                create_with_new_property,
                True,
                {"runId": suffix},
            )
            same_query_write_read = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"SET n.`{new_property}` = 'updated' RETURN n.`{new_property}`"
            )
            expected_write_read = execute_result(neo_user, args.neo4j_database, same_query_write_read, {"runId": suffix})
            actual_write_read = execute_result(gql_user, args.gql_database, same_query_write_read, {"runId": suffix})
            if expected_write_read != actual_write_read or not expected_write_read[0]:
                raise AssertionError(
                    "same-query write/read without READ PROPERTY grant differs: "
                    f"Neo4j={expected_write_read!r}; GrafQLite={actual_write_read!r}"
                )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) RETURN n.`{new_property}`",
                    {"runId": suffix},
                )
                if rows != [("updated",)]:
                    raise AssertionError(f"same-query write/read did not persist in {database}: {rows!r}")
            print(f"PASS same-query SET/RETURN without READ grant: {expected_write_read[1]}")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY READ {{{new_property}}} ON GRAPH * NODES `{label}` TO `{role}`")
            masked_write_read = execute_result(neo_user, args.neo4j_database, same_query_write_read, {"runId": suffix})
            masked_write_read_gql = execute_result(gql_user, args.gql_database, same_query_write_read, {"runId": suffix})
            if masked_write_read != masked_write_read_gql or not masked_write_read[0] or masked_write_read[1] != [("updated",)]:
                raise AssertionError(
                    "same-query DENY READ must preserve the writer's just-written value: "
                    f"Neo4j={masked_write_read!r}; GrafQLite={masked_write_read_gql!r}"
                )
            for driver, admin_db, database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) RETURN n.`{new_property}`",
                    {"runId": suffix},
                )
                if rows != [("updated",)]:
                    raise AssertionError(f"DENY READ masked or lost the write in {database}: {rows!r}")
                admin(driver, admin_db, f"REVOKE DENY READ {{{new_property}}} ON GRAPH * NODES `{label}` FROM `{role}`")
            print("PASS same-query DENY READ preserves the just-written return and the persisted write")
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` FROM `{role}`")

            create_relationship_with_new_property = (
                f"MATCH (n:`{label}` {{runId: $runId, name: 'Ada'}}) "
                f"CREATE (n)-[r:`{new_relationship_type}` {{runId: $runId, `{new_relationship_property}`: 'x'}}]->(n) "
                "RETURN count(r) AS created"
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ON GRAPH * RELATIONSHIPS `{new_relationship_type}` TO `{role}`")
                admin(driver, admin_db, f"GRANT SET PROPERTY {{*}} ON GRAPH * RELATIONSHIPS `{new_relationship_type}` TO `{role}`")
            compare_graph_write(
                "relationship CREATE requires database grants for new type and property tokens",
                create_relationship_with_new_property,
                False,
                {"runId": suffix},
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW RELATIONSHIP TYPE ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "relationship CREATE still needs the new property token privilege",
                create_relationship_with_new_property,
                False,
                {"runId": suffix},
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "relationship CREATE with property and token grants",
                create_relationship_with_new_property,
                True,
                {"runId": suffix},
            )

            merge_with_new_property = (
                f"MERGE (n:`{label}` {{runId: $runId, name: 'Ada', `{merge_property}`: 'merge'}}) "
                "RETURN count(n) AS merged"
            )
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT READ {{{merge_property}}} ON GRAPH * NODES `{label}` TO `{role}`")
                admin(driver, admin_db, f"GRANT SET PROPERTY {{{merge_property}}} ON GRAPH * NODES `{label}` TO `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` FROM `{role}`")
            compare_graph_write(
                "MERGE property maps require the new-property token privilege",
                merge_with_new_property,
                False,
                {"runId": suffix},
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(
                    driver,
                    database,
                    f"MATCH (n:`{label}` {{runId: $runId, `{merge_property}`: 'merge'}}) RETURN count(n)",
                    {"runId": suffix},
                )
                if rows != [(0,)]:
                    raise AssertionError(f"denied MERGE left data on {database}: {rows!r}")
            for driver, admin_db, data_db in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE NEW PROPERTY NAME ON DATABASE `{data_db}` TO `{role}`")
            compare_graph_write(
                "MERGE property maps succeed after graph and token grants",
                merge_with_new_property,
                True,
                {"runId": suffix},
            )
            for driver, database in ((neo, args.neo4j_database), (gql, args.gql_database)):
                rows = consume(driver, database, f"MATCH (n:`{label}` {{runId: $runId, `{merge_property}`: 'merge'}}) RETURN count(n)", {"runId": suffix})
                if rows != [(1,)]:
                    raise AssertionError(f"MERGE property-map result was not persisted on {database}: {rows!r}")

            delete_node = f"MATCH (n:`{delete_label}`) DELETE n RETURN 1 AS deleted"
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * NODES `{delete_label}` TO `{role}`")
            compare_graph_write("DELETE denied without a label grant", delete_node, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DELETE ON GRAPH * NODES `{delete_label}` TO `{role}`")
                admin(driver, admin_db, f"DENY DELETE ON GRAPH * NODES `{delete_label}` TO `{role}`")
            compare_graph_write("DENY DELETE overrides the label-scoped grant", delete_node, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY DELETE ON GRAPH * NODES `{delete_label}` FROM `{role}`")
            compare_graph_write("REVOKE DENY restores label-scoped DELETE", delete_node, True)

            conditional_scope = f"FOR (n:`{label}`) WHERE n.classification = 'public'"
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY TRAVERSE ON GRAPH * {conditional_scope} TO `{role}`")
            query = f"MATCH (n:`{label}` {{runId: $runId}}) RETURN n.name ORDER BY n.name"
            for name, expected_rows in (
                ("DENY TRAVERSE overrides conditional GRANT", []),
            ):
                expected = execute_result(neo_user, args.neo4j_database, query, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, query, {"runId": suffix})
                if expected != (True, expected_rows, None) or actual != expected:
                    raise AssertionError(f"{name}: Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {name}: {expected[1]}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY TRAVERSE ON GRAPH * {conditional_scope} FROM `{role}`")
            expected = execute_result(neo_user, args.neo4j_database, query, {"runId": suffix})
            actual = execute_result(gql_user, args.gql_database, query, {"runId": suffix})
            if expected != (True, [("Ada",)], None) or actual != expected:
                raise AssertionError(f"REVOKE DENY restores conditional traversal: Neo4j={expected!r}; GrafQLite={actual!r}")
            print(f"PASS REVOKE DENY restores conditional traversal: {expected[1]}")

            path_scope = (
                f"FOR (n:{path_start_label}) WHERE n.name = 'start'"
            )
            path_query = f"MATCH (n:{path_start_label}) RETURN count(n) AS nodes"

            def compare_path_traversal(name: str, want_count: int) -> None:
                expected = execute_result(neo_user, args.neo4j_database, path_query, {"runId": suffix})
                actual = execute_result(gql_user, args.gql_database, path_query, {"runId": suffix})
                wanted = (True, [(want_count,)], None)
                if expected != wanted or actual != expected:
                    raise AssertionError(f"{name}: expected {wanted!r}; Neo4j={expected!r}; GrafQLite={actual!r}")
                print(f"PASS {name}: {expected[1]}")

            compare_path_traversal("predicate-scoped TRAVERSE denies an ungranted label", 0)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT TRAVERSE ON GRAPH * {path_scope} TO `{role}`")
            compare_path_traversal("predicate-scoped TRAVERSE exposes its matching node", 1)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY TRAVERSE ON GRAPH * {path_scope} TO `{role}`")
            compare_path_traversal("predicate-scoped DENY overrides its grant", 0)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY TRAVERSE ON GRAPH * {path_scope} FROM `{role}`")
            compare_path_traversal("revoking predicate-scoped DENY restores traversal", 1)

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE COMPOSITE DATABASE ON DBMS TO `{role}`")
                admin(driver, admin_db, f"CREATE DATABASE `{standard_target}` WAIT")
                admin(driver, admin_db, f"CREATE DATABASE `{standard_replace_target}` WAIT")

            def compare_database_admin(name: str, statement: str, want: bool) -> None:
                expected = execute_result(neo_user, "system", statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want or actual[0] != want:
                    raise AssertionError(
                        f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want and expected[2][0] != actual[2][0]:
                    raise AssertionError(
                        f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}"
                    )
                print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

            schema_indexes = [
                (
                    f"CREATE RANGE INDEX parity_range_{suffix} FOR (n:ParityRange{suffix}) ON (n.value)",
                    f"DROP INDEX parity_range_{suffix}",
                ),
                (
                    f"CREATE FULLTEXT INDEX parity_fulltext_{suffix} FOR (n:ParityFulltext{suffix}) ON EACH [n.value]",
                    f"DROP INDEX parity_fulltext_{suffix}",
                ),
                (
                    f"CREATE VECTOR INDEX parity_vector_{suffix} FOR (n:ParityVector{suffix}) ON (n.embedding) "
                    "OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
                    f"DROP INDEX parity_vector_{suffix}",
                ),
                (
                    f"CREATE RANGE INDEX parity_relationship_range_{suffix} "
                    f"FOR ()-[r:ParityRelationship{suffix}]-() ON (r.value)",
                    f"DROP INDEX parity_relationship_range_{suffix}",
                ),
            ]

            def compare_schema_ddl(name: str, statement: str, want: bool) -> None:
                expected = execute_result(neo_user, args.neo4j_database, statement, {})
                actual = execute_result(gql_user, args.gql_database, statement, {})
                if expected[0] != want or actual[0] != want:
                    raise AssertionError(
                        f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want and expected[2][0] != actual[2][0]:
                    raise AssertionError(
                        f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}"
                    )
                print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

            for create_statement, _ in schema_indexes:
                compare_schema_ddl("typed index DDL denied without CREATE INDEX", create_statement, False)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT CREATE INDEX ON DATABASE `{index_database}` TO `{role}`")
            for create_statement, _ in schema_indexes:
                compare_schema_ddl("node/relationship RANGE/FULLTEXT/VECTOR DDL with CREATE INDEX", create_statement, True)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"DENY CREATE INDEX ON DATABASE `{index_database}` TO `{role}`")
            compare_schema_ddl(
                "DENY CREATE INDEX overrides grant",
                f"CREATE RANGE INDEX parity_denied_{suffix} FOR (n:ParityDenied{suffix}) ON (n.value)",
                False,
            )
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE DENY CREATE INDEX ON DATABASE `{index_database}` FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT CREATE INDEX ON DATABASE `{index_database}` FROM `{role}`")
            for _, drop_statement in schema_indexes:
                compare_schema_ddl("typed index drop denied without DROP INDEX", drop_statement, False)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT DROP INDEX ON DATABASE `{index_database}` TO `{role}`")
                admin(driver, admin_db, f"DENY DROP INDEX ON DATABASE `{index_database}` TO `{role}`")
            compare_schema_ddl("DENY DROP INDEX overrides grant", schema_indexes[0][1], False)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE DENY DROP INDEX ON DATABASE `{index_database}` FROM `{role}`")
            for _, drop_statement in schema_indexes:
                compare_schema_ddl("typed index drop with DROP INDEX", drop_statement, True)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT DROP INDEX ON DATABASE `{index_database}` FROM `{role}`")

            constraint_ddl = [
                (
                    unique_constraint_name,
                    f"CREATE CONSTRAINT `{unique_constraint_name}` FOR (n:`{unique_constraint_label}`) REQUIRE n.value IS UNIQUE",
                ),
                (
                    privilege_constraint_names[1],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[1]}` FOR (n:`ParityNodeKey{suffix}`) REQUIRE n.value IS NODE KEY",
                ),
                (
                    privilege_constraint_names[2],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[2]}` FOR (n:`ParityNodeExists{suffix}`) REQUIRE n.value IS NOT NULL",
                ),
                (
                    privilege_constraint_names[3],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[3]}` FOR (n:`ParityNodeType{suffix}`) REQUIRE n.value IS :: STRING",
                ),
                (
                    privilege_constraint_names[4],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[4]}` FOR ()-[r:PARITY_REL_UNIQUE_{suffix}]-() REQUIRE r.value IS UNIQUE",
                ),
                (
                    privilege_constraint_names[5],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[5]}` FOR ()-[r:PARITY_REL_KEY_{suffix}]-() REQUIRE r.value IS RELATIONSHIP KEY",
                ),
                (
                    privilege_constraint_names[6],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[6]}` FOR ()-[r:PARITY_REL_EXISTS_{suffix}]-() REQUIRE r.value IS NOT NULL",
                ),
                (
                    privilege_constraint_names[7],
                    f"CREATE CONSTRAINT `{privilege_constraint_names[7]}` FOR ()-[r:PARITY_REL_TYPE_{suffix}]-() REQUIRE r.value IS :: STRING",
                ),
            ]
            for constraint_name, create_statement in constraint_ddl:
                drop_statement = f"DROP CONSTRAINT `{constraint_name}`"
                compare_schema_ddl(f"{constraint_name} requires CREATE CONSTRAINT", create_statement, False)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"GRANT CREATE CONSTRAINT ON DATABASE `{index_database}` TO `{role}`")
                    admin(driver, admin_db, f"DENY CREATE CONSTRAINT ON DATABASE `{index_database}` TO `{role}`")
                compare_schema_ddl(f"DENY CREATE CONSTRAINT overrides grant for {constraint_name}", create_statement, False)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"REVOKE DENY CREATE CONSTRAINT ON DATABASE `{index_database}` FROM `{role}`")
                compare_schema_ddl(f"CREATE CONSTRAINT grant permits {constraint_name}", create_statement, True)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"REVOKE GRANT CREATE CONSTRAINT ON DATABASE `{index_database}` FROM `{role}`")
                compare_schema_ddl(f"{constraint_name} drop requires DROP CONSTRAINT", drop_statement, False)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"GRANT DROP CONSTRAINT ON DATABASE `{index_database}` TO `{role}`")
                    admin(driver, admin_db, f"DENY DROP CONSTRAINT ON DATABASE `{index_database}` TO `{role}`")
                compare_schema_ddl(f"DENY DROP CONSTRAINT overrides grant for {constraint_name}", drop_statement, False)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"REVOKE DENY DROP CONSTRAINT ON DATABASE `{index_database}` FROM `{role}`")
                compare_schema_ddl(f"DROP CONSTRAINT grant permits {constraint_name}", drop_statement, True)
                for driver, admin_db, index_database in (
                    (neo, "system", args.neo4j_database),
                    (gql, args.gql_database, args.gql_database),
                ):
                    admin(driver, admin_db, f"REVOKE GRANT DROP CONSTRAINT ON DATABASE `{index_database}` FROM `{role}`")

            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"GRANT ALL DATABASE PRIVILEGES ON DATABASE `{index_database}` TO `{role}`")
            aggregate_index = (
                f"CREATE RANGE INDEX `{aggregate_index_name}` FOR (n:`{aggregate_index_label}`) ON (n.value)"
            )
            aggregate_constraint = (
                f"CREATE CONSTRAINT `{aggregate_constraint_name}` FOR (n:`{aggregate_constraint_label}`) "
                "REQUIRE n.value IS UNIQUE"
            )
            aggregate_denied_constraint = (
                f"CREATE CONSTRAINT `{aggregate_denied_constraint_name}` "
                f"FOR (n:`{aggregate_denied_constraint_label}`) REQUIRE n.value IS UNIQUE"
            )
            compare_schema_ddl("ALL DATABASE PRIVILEGES includes CREATE INDEX", aggregate_index, True)
            compare_schema_ddl("ALL DATABASE PRIVILEGES includes CREATE CONSTRAINT", aggregate_constraint, True)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"DENY CREATE CONSTRAINT ON DATABASE `{index_database}` TO `{role}`")
            compare_schema_ddl("specific DENY overrides ALL DATABASE PRIVILEGES", aggregate_denied_constraint, False)
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE DENY CREATE CONSTRAINT ON DATABASE `{index_database}` FROM `{role}`")
            compare_schema_ddl("revoke DENY restores ALL DATABASE PRIVILEGES", aggregate_denied_constraint, True)
            compare_schema_ddl(
                "ALL DATABASE PRIVILEGES includes DROP CONSTRAINT",
                f"DROP CONSTRAINT `{aggregate_constraint_name}`",
                True,
            )
            compare_schema_ddl(
                "ALL DATABASE PRIVILEGES includes DROP CONSTRAINT after specific DENY",
                f"DROP CONSTRAINT `{aggregate_denied_constraint_name}`",
                True,
            )
            compare_schema_ddl("ALL DATABASE PRIVILEGES includes DROP INDEX", f"DROP INDEX `{aggregate_index_name}`", True)
            compare_database_admin(
                "ALL DATABASE PRIVILEGES does not include DBMS CREATE DATABASE",
                f"CREATE DATABASE `{aggregate_database_target}` WAIT",
                False,
            )
            for constraint_name, create_statement in constraint_ddl:
                compare_schema_ddl(
                    f"ALL DATABASE PRIVILEGES creates {constraint_name}",
                    create_statement,
                    True,
                )
            for constraint_name, _ in constraint_ddl:
                compare_schema_ddl(
                    f"ALL DATABASE PRIVILEGES drops {constraint_name}",
                    f"DROP CONSTRAINT `{constraint_name}`",
                    True,
                )
            for driver, admin_db, index_database in (
                (neo, "system", args.neo4j_database),
                (gql, args.gql_database, args.gql_database),
            ):
                admin(driver, admin_db, f"REVOKE GRANT ALL DATABASE PRIVILEGES ON DATABASE `{index_database}` FROM `{role}`")
            compare_schema_ddl("revoking ALL DATABASE PRIVILEGES removes schema authority", aggregate_index, False)

            replace_standard_absent = f"CREATE OR REPLACE DATABASE `{standard_absent_target}` WAIT"
            replace_standard_existing = f"CREATE OR REPLACE DATABASE `{standard_replace_target}` WAIT"
            compare_database_admin(
                "CREATE OR REPLACE DATABASE requires CREATE DATABASE",
                replace_standard_absent,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE DATABASE ON DBMS TO `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE absent database still requires DROP DATABASE",
                replace_standard_absent,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DROP DATABASE ON DBMS TO `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE absent database with CREATE and DROP",
                replace_standard_absent,
                True,
            )
            compare_database_admin(
                "CREATE OR REPLACE existing database with CREATE and DROP",
                replace_standard_existing,
                True,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT DROP DATABASE ON DBMS FROM `{role}`")

            replace_missing = f"CREATE OR REPLACE COMPOSITE DATABASE `{fresh_composite}` WAIT"
            replace_standard = f"CREATE OR REPLACE COMPOSITE DATABASE `{standard_target}` WAIT"
            compare_database_admin(
                "CREATE OR REPLACE absent composite requires DROP COMPOSITE DATABASE",
                replace_missing,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DROP COMPOSITE DATABASE ON DBMS TO `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE absent composite with both privileges",
                replace_missing,
                True,
            )
            replace_composite_as_standard = f"CREATE OR REPLACE DATABASE `{fresh_composite}` WAIT"
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT DROP COMPOSITE DATABASE ON DBMS FROM `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE DATABASE replacing composite requires DROP COMPOSITE DATABASE",
                replace_composite_as_standard,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DROP COMPOSITE DATABASE ON DBMS TO `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE DATABASE replaces composite with DROP COMPOSITE DATABASE",
                replace_composite_as_standard,
                True,
            )
            compare_database_admin(
                "composite replacement of standard database requires DROP DATABASE",
                replace_standard,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DROP DATABASE ON DBMS TO `{role}`")
            compare_database_admin(
                "composite replacement of standard database with both drop privileges",
                replace_standard,
                True,
            )

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"CREATE DATABASE `{lifecycle_target}` WAIT")
                admin(driver, admin_db, f"CREATE DATABASE `{lifecycle_other_target}` WAIT")
                admin(driver, admin_db, f"STOP DATABASE `{lifecycle_target}` WAIT")
                admin(driver, admin_db, f"STOP DATABASE `{lifecycle_other_target}` WAIT")

            start_database = f"START DATABASE `{lifecycle_target}` WAIT"
            start_other_database = f"START DATABASE `{lifecycle_other_target}` WAIT"
            stop_database = f"STOP DATABASE `{lifecycle_target}` WAIT"
            stop_other_database = f"STOP DATABASE `{lifecycle_other_target}` WAIT"
            compare_database_admin("START DATABASE requires START", start_database, False)
            compare_database_admin("START DATABASE requires a grant for that database", start_other_database, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT START ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("START DATABASE with scoped START", start_database, True)
            compare_database_admin("START grant does not authorize another database", start_other_database, False)

            compare_database_admin("STOP DATABASE requires STOP", stop_database, False)
            compare_database_admin("STOP DATABASE requires a grant for that database", stop_other_database, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT STOP ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("STOP DATABASE with scoped STOP", stop_database, True)
            compare_database_admin("STOP grant does not authorize another database", stop_other_database, False)
            compare_database_admin("START DATABASE with scoped START after STOP", start_database, True)

            def compare_database_query_access(name: str, want: bool) -> None:
                expected = execute_result(neo_user, lifecycle_target, "RETURN 1", {})
                actual = execute_result(gql_user, lifecycle_target, "RETURN 1", {})
                if expected[0] != want or actual[0] != want:
                    raise AssertionError(
                        f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want and expected[2] != actual[2]:
                    raise AssertionError(
                        f"{name}: Neo4j access error={expected[2]!r}; GrafQLite={actual[2]!r}"
                    )
                print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

            compare_database_query_access("database ACCESS is required to run a query", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT ACCESS ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_query_access("scoped ACCESS grant permits a query", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY ACCESS ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_query_access("DENY ACCESS overrides scoped grant", False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY ACCESS ON DATABASE `{lifecycle_target}` FROM `{role}`")
            compare_database_query_access("revoking DENY ACCESS restores scoped grant", True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT ACCESS ON DATABASE `{lifecycle_target}` FROM `{role}`")
            compare_database_query_access("revoking ACCESS grant denies subsequent queries", False)

            set_access_read_only = f"ALTER DATABASE `{lifecycle_target}` SET ACCESS READ ONLY WAIT"
            set_access_read_write = f"ALTER DATABASE `{lifecycle_target}` SET ACCESS READ WRITE WAIT"
            compare_database_admin("ALTER DATABASE ACCESS requires SET DATABASE ACCESS", set_access_read_only, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET DATABASE ACCESS ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("ALTER DATABASE ACCESS with scoped privilege", set_access_read_only, True)
            compare_database_admin("restore ALTER DATABASE READ WRITE", set_access_read_write, True)

            set_default_language = f"ALTER DATABASE `{lifecycle_target}` SET DEFAULT LANGUAGE CYPHER 25 WAIT"
            compare_database_admin(
                "ALTER DATABASE DEFAULT LANGUAGE requires SET DATABASE DEFAULT LANGUAGE",
                set_default_language,
                False,
            )

            def compare_default_language(name: str, expected_language: str) -> None:
                expected = consume(
                    neo,
                    "system",
                    f"SHOW DATABASES YIELD name, defaultLanguage WHERE name = '{lifecycle_target}' RETURN defaultLanguage",
                )
                actual = consume(
                    gql,
                    args.gql_database,
                    f"SHOW DATABASES YIELD name, defaultLanguage WHERE name = '{lifecycle_target}' RETURN defaultLanguage",
                )
                wanted = [(expected_language,)]
                if expected != wanted or actual != expected:
                    raise AssertionError(
                        f"{name}: expected {wanted!r}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                print(f"PASS {name}: {expected!r}")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("ALTER DATABASE DEFAULT LANGUAGE with scoped privilege", set_default_language, True)
            compare_default_language("scoped SET DATABASE DEFAULT LANGUAGE takes effect", "CYPHER 25")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("DENY SET DATABASE DEFAULT LANGUAGE overrides its grant", set_default_language, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` FROM `{role}`")
            compare_database_admin("revoking DENY restores scoped default-language access", set_default_language, True)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE GRANT SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` FROM `{role}`")

            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SET DATABASE DEFAULT LANGUAGE ON DBMS TO `{role}`")
            compare_database_admin("DBMS SET DATABASE DEFAULT LANGUAGE grants target database", set_default_language, True)
            compare_default_language("DBMS SET DATABASE DEFAULT LANGUAGE takes effect", "CYPHER 25")
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` TO `{role}`")
            compare_database_admin("target DENY overrides DBMS default-language grant", set_default_language, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SET DATABASE DEFAULT LANGUAGE ON DATABASE `{lifecycle_target}` FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT SET DATABASE DEFAULT LANGUAGE ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"ALTER DATABASE `{lifecycle_target}` SET DEFAULT LANGUAGE CYPHER 5 WAIT")
            compare_default_language("administrator restores the fixture default language", "CYPHER 5")

            server_ids = {
                "neo4j": consume(neo, "system", "SHOW SERVERS YIELD serverId RETURN serverId")[0][0],
                "gql": consume(gql, args.gql_database, "SHOW SERVERS YIELD serverId RETURN serverId")[0][0],
            }

            def compare_server_admin(name: str, statement_for: Any, want: bool) -> None:
                neo_statement = statement_for(server_ids["neo4j"])
                gql_statement = statement_for(server_ids["gql"])
                expected = execute_result(neo_user, "system", neo_statement, {})
                actual = execute_result(gql_user, args.gql_database, gql_statement, {})
                if expected[0] != want or actual[0] != want:
                    raise AssertionError(
                        f"{name}: expected success={want}; Neo4j={expected!r}; GrafQLite={actual!r}"
                    )
                if not want and expected[2][0] != actual[2][0]:
                    raise AssertionError(
                        f"{name}: Neo4j error={expected[2]!r}; GrafQLite error={actual[2]!r}"
                    )
                print(f"PASS {name}: {expected[2][0] if not want else 'success'}")

            def enable_server_statement(server_id: str) -> str:
                return f"ENABLE SERVER '{server_id}'"

            compare_server_admin(
                "ENABLE SERVER is denied without an applicable grant",
                enable_server_statement,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SERVER MANAGEMENT ON DBMS TO `{role}`")
            compare_server_admin(
                "ENABLE SERVER accepts SERVER MANAGEMENT",
                enable_server_statement,
                True,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"DENY SERVER MANAGEMENT ON DBMS TO `{role}`")
            compare_server_admin(
                "DENY SERVER MANAGEMENT overrides its grant for ENABLE SERVER",
                enable_server_statement,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"REVOKE DENY SERVER MANAGEMENT ON DBMS FROM `{role}`")
                admin(driver, admin_db, f"REVOKE GRANT SERVER MANAGEMENT ON DBMS FROM `{role}`")

            compare_server_admin(
                "SHOW SERVERS requires SHOW SERVERS or SERVER MANAGEMENT",
                lambda _server_id: "SHOW SERVERS",
                False,
            )
            compare_server_admin(
                "DRYRUN REALLOCATE DATABASES requires SERVER MANAGEMENT",
                lambda _server_id: "DRYRUN REALLOCATE DATABASES",
                False,
            )
            compare_server_admin(
                "DRYRUN DEALLOCATE DATABASES requires SERVER MANAGEMENT",
                lambda server_id: f"DRYRUN DEALLOCATE DATABASES FROM SERVER '{server_id}'",
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SERVER MANAGEMENT ON DBMS TO `{role}`")
            compare_server_admin(
                "SHOW SERVERS with SERVER MANAGEMENT",
                lambda _server_id: "SHOW SERVERS",
                True,
            )
            compare_server_admin(
                "DRYRUN REALLOCATE DATABASES with SERVER MANAGEMENT",
                lambda _server_id: "DRYRUN REALLOCATE DATABASES",
                True,
            )
            deallocate_statement = lambda server_id: f"DRYRUN DEALLOCATE DATABASES FROM SERVER '{server_id}'"
            deallocate_results = (
                execute_result(neo_user, "system", deallocate_statement(server_ids["neo4j"]), {}),
                execute_result(gql_user, args.gql_database, deallocate_statement(server_ids["gql"]), {}),
            )
            for engine, result in zip(("Neo4j", "GrafQLite"), deallocate_results):
                if result[2] is not None and result[2][0] == "Neo.ClientError.Security.Forbidden":
                    raise AssertionError(f"{engine} denied DRYRUN DEALLOCATE despite SERVER MANAGEMENT: {result!r}")
                if result[2] is None or result[2][0] != "Neo.ClientError.Statement.ArgumentError":
                    raise AssertionError(f"{engine} returned unexpected single-server DEALLOCATE result: {result!r}")
                if "can't move databases with only one primary" not in result[2][1].lower():
                    raise AssertionError(f"{engine} single-primary DEALLOCATE explanation differs: {result[2]!r}")
                if result[2][2] != "51N41":
                    raise AssertionError(f"{engine} single-primary DEALLOCATE GQL status = {result[2][2]!r}; want 51N41")
            normalized_deallocation_errors = (
                normalize_deallocation_error(deallocate_results[0], server_ids["neo4j"]),
                normalize_deallocation_error(deallocate_results[1], server_ids["gql"]),
            )
            if normalized_deallocation_errors[0] != normalized_deallocation_errors[1]:
                raise AssertionError(
                    "single-primary DEALLOCATE error details differ after normalizing "
                    f"server IDs, default database names, and database ordering: {normalized_deallocation_errors!r}"
                )
            print(
                "PASS DRYRUN DEALLOCATE DATABASES authorization and 51N41 GQL status with SERVER MANAGEMENT; "
                f"single-server execution limits: Neo4j={deallocate_results[0][2]}, GrafQLite={deallocate_results[1][2]}"
            )
            compare_server_admin(
                "ENABLE SERVER requires SERVER MANAGEMENT",
                lambda server_id: f"ENABLE SERVER '{server_id}'",
                True,
            )

            create_alias = f"CREATE ALIAS `{alias_name}` FOR DATABASE `{standard_replace_target}`"
            replace_absent_alias = f"CREATE OR REPLACE ALIAS `{alias_replace_name}` FOR DATABASE `{standard_replace_target}`"
            replace_existing_alias = f"CREATE OR REPLACE ALIAS `{alias_name}` FOR DATABASE `{lifecycle_target}`"
            show_alias = f"SHOW ALIAS `{alias_name}` FOR DATABASE"
            alter_alias = f"ALTER ALIAS `{alias_name}` SET DATABASE TARGET `{lifecycle_target}`"
            drop_alias = f"DROP ALIAS `{alias_name}` FOR DATABASE"
            drop_if_exists_alias = f"DROP ALIAS `{alias_name}` IF EXISTS FOR DATABASE"

            compare_database_admin("CREATE ALIAS requires CREATE ALIAS", create_alias, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT CREATE ALIAS ON DBMS TO `{role}`")
            compare_database_admin("CREATE ALIAS with CREATE ALIAS", create_alias, True)
            compare_database_admin("SHOW ALIAS requires SHOW ALIAS", show_alias, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT SHOW ALIAS ON DBMS TO `{role}`")
            compare_database_admin("SHOW ALIAS with SHOW ALIAS", show_alias, True)
            compare_database_admin("ALTER ALIAS requires ALTER ALIAS", alter_alias, False)
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT ALTER ALIAS ON DBMS TO `{role}`")
            compare_database_admin("ALTER ALIAS with ALTER ALIAS", alter_alias, True)
            compare_database_admin("DROP ALIAS requires DROP ALIAS", drop_alias, False)
            compare_database_admin("DROP ALIAS IF EXISTS requires DROP ALIAS when present", drop_if_exists_alias, False)
            compare_database_admin(
                "CREATE OR REPLACE absent ALIAS requires DROP ALIAS",
                replace_absent_alias,
                False,
            )
            for driver, admin_db in ((neo, "system"), (gql, args.gql_database)):
                admin(driver, admin_db, f"GRANT DROP ALIAS ON DBMS TO `{role}`")
            compare_database_admin(
                "CREATE OR REPLACE absent ALIAS with CREATE and DROP",
                replace_absent_alias,
                True,
            )
            compare_database_admin(
                "CREATE OR REPLACE existing ALIAS with CREATE and DROP",
                replace_existing_alias,
                True,
            )
            compare_database_admin("DROP ALIAS with DROP ALIAS", drop_alias, True)
            compare_database_admin("DROP ALIAS IF EXISTS accepts a missing alias", drop_if_exists_alias, True)
        finally:
            for session in owner_sessions:
                session.close()
            neo_user.close()
            gql_user.close()
            if neo_owner is not None:
                neo_owner.close()
            if gql_owner is not None:
                gql_owner.close()
    except Exception as exc:
        failure = str(exc)
    finally:
        for driver, admin_db, data_db, _ in reversed(prepared):
            for constraint_name in (*privilege_constraint_names, aggregate_constraint_name, aggregate_denied_constraint_name):
                try:
                    consume(driver, data_db, f"DROP CONSTRAINT `{constraint_name}` IF EXISTS")
                except Exception as exc:
                    failure = f"{failure}; constraint cleanup failed in {data_db}: {exc}" if failure else f"constraint cleanup failed in {data_db}: {exc}"
            try:
                consume(driver, data_db, f"DROP INDEX `{procedure_output_index}` IF EXISTS")
            except Exception as exc:
                failure = f"{failure}; procedure-output index cleanup failed in {data_db}: {exc}" if failure else f"procedure-output index cleanup failed in {data_db}: {exc}"
            try:
                consume(driver, data_db, f"MATCH (n:`{procedure_output_label}`) DETACH DELETE n")
            except Exception as exc:
                failure = f"{failure}; procedure-output graph cleanup failed in {data_db}: {exc}" if failure else f"procedure-output graph cleanup failed in {data_db}: {exc}"
            try:
                consume(driver, data_db, f"DROP INDEX `{aggregate_index_name}` IF EXISTS")
            except Exception as exc:
                failure = f"{failure}; index cleanup failed in {data_db}: {exc}" if failure else f"index cleanup failed in {data_db}: {exc}"
            try:
                consume(driver, data_db, f"MATCH (n:`{label}` {{runId: $runId}}) DETACH DELETE n", {"runId": suffix})
            except Exception as exc:
                failure = f"{failure}; cleanup failed in {data_db}: {exc}" if failure else f"cleanup failed in {data_db}: {exc}"
            for disposable_label in (create_label, delete_label, path_start_label, set_remove_label, tx_label_privilege_label, tx_set_label, tx_new_label, tx_delete_label, tx_merge_label, fresh_scoped_label, conditional_then_label, conditional_else_label, case_sensitive_label, case_distinct_label, case_relationship_node_label):
                try:
                    consume(driver, data_db, f"MATCH (n:`{disposable_label}`) DETACH DELETE n")
                except Exception as exc:
                    failure = f"{failure}; graph-write cleanup failed for {disposable_label} in {data_db}: {exc}" if failure else f"graph-write cleanup failed for {disposable_label} in {data_db}: {exc}"
            for alias in (alias_name, alias_replace_name):
                try:
                    admin(driver, admin_db, f"DROP ALIAS `{alias}` IF EXISTS FOR DATABASE")
                except Exception as exc:
                    failure = f"{failure}; alias cleanup failed for {alias}: {exc}" if failure else f"alias cleanup failed for {alias}: {exc}"
            for database_name in (
                fresh_composite,
                aggregate_database_target,
                standard_target,
                standard_replace_target,
                standard_absent_target,
                lifecycle_target,
                lifecycle_other_target,
            ):
                try:
                    admin(driver, admin_db, f"DROP DATABASE `{database_name}` IF EXISTS DESTROY DATA WAIT")
                except Exception as exc:
                    failure = f"{failure}; database cleanup failed for {database_name}: {exc}" if failure else f"database cleanup failed for {database_name}: {exc}"
            try:
                admin(driver, admin_db, f"DROP USER `{user}` IF EXISTS")
                admin(driver, admin_db, f"DROP USER `{credential_user}` IF EXISTS")
                admin(driver, admin_db, f"DROP USER `{impersonation_user}` IF EXISTS")
                admin(driver, admin_db, f"DROP USER `{impersonation_target}` IF EXISTS")
                admin(driver, admin_db, f"DROP USER `{tx_user}` IF EXISTS")
                for managed_user in (created_user, replace_user, tagged_user, drop_user, renamed_user, rename_user):
                    admin(driver, admin_db, f"DROP USER `{managed_user}` IF EXISTS")
                for disposable_role in (created_role, renamed_role, replace_role):
                    admin(driver, admin_db, f"DROP ROLE `{disposable_role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{credential_role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{impersonation_role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{impersonation_target_role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{tx_role}` IF EXISTS")
                admin(driver, admin_db, f"DROP ROLE `{managed_role}` IF EXISTS")
            except Exception as exc:
                failure = f"{failure}; principal cleanup failed in {admin_db}: {exc}" if failure else f"principal cleanup failed in {admin_db}: {exc}"
        neo.close()
        gql.close()
    if failure:
        print(f"PRIVILEGE ENFORCEMENT PARITY: FAIL: {failure}", file=sys.stderr)
        return 1
    print("PRIVILEGE ENFORCEMENT PARITY: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
