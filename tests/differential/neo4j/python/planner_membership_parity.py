#!/usr/bin/env python3
"""Compare selected cardinality estimates with Neo4j 5.26."""

from __future__ import annotations

import argparse
import math
import sys
from typing import Any

from neo4j import GraphDatabase

FOUR_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerFourSegmentPerson)-[:PlannerFourR]->"
    "(b:PlannerFourSegmentPerson)-[:PlannerFourS]->"
    "(c:PlannerFourSegmentPerson)-[:PlannerFourT]->"
    "(d:PlannerFourSegmentPerson)-[:PlannerFourU]->"
    "(e:PlannerFourSegmentPerson)){1,2} RETURN 1 AS matched"
)
FIVE_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerFiveSegmentPerson)-[:PlannerFiveR]->"
    "(b:PlannerFiveSegmentPerson)-[:PlannerFiveS]->"
    "(c:PlannerFiveSegmentPerson)-[:PlannerFiveT]->"
    "(d:PlannerFiveSegmentPerson)-[:PlannerFiveU]->"
    "(e:PlannerFiveSegmentPerson)-[:PlannerFiveV]->"
    "(f:PlannerFiveSegmentPerson)){1,2} RETURN 1 AS matched"
)
SIX_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerSixSegmentPerson)-[:PlannerSixR]->"
    "(b:PlannerSixSegmentPerson)-[:PlannerSixS]->"
    "(c:PlannerSixSegmentPerson)-[:PlannerSixT]->"
    "(d:PlannerSixSegmentPerson)-[:PlannerSixU]->"
    "(e:PlannerSixSegmentPerson)-[:PlannerSixV]->"
    "(f:PlannerSixSegmentPerson)-[:PlannerSixW]->"
    "(g:PlannerSixSegmentPerson)){1,2} RETURN 1 AS matched"
)
SEVEN_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerSevenSegmentPerson)-[:PlannerSevenR]->"
    "(b:PlannerSevenSegmentPerson)-[:PlannerSevenS]->"
    "(c:PlannerSevenSegmentPerson)-[:PlannerSevenT]->"
    "(d:PlannerSevenSegmentPerson)-[:PlannerSevenU]->"
    "(e:PlannerSevenSegmentPerson)-[:PlannerSevenV]->"
    "(f:PlannerSevenSegmentPerson)-[:PlannerSevenW]->"
    "(g:PlannerSevenSegmentPerson)-[:PlannerSevenX]->"
    "(h:PlannerSevenSegmentPerson)){1,2} RETURN 1 AS matched"
)
EIGHT_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerEightSegmentPerson)-[:PlannerEightR]->"
    "(b:PlannerEightSegmentPerson)-[:PlannerEightS]->"
    "(c:PlannerEightSegmentPerson)-[:PlannerEightT]->"
    "(d:PlannerEightSegmentPerson)-[:PlannerEightU]->"
    "(e:PlannerEightSegmentPerson)-[:PlannerEightV]->"
    "(f:PlannerEightSegmentPerson)-[:PlannerEightW]->"
    "(g:PlannerEightSegmentPerson)-[:PlannerEightX]->"
    "(h:PlannerEightSegmentPerson)-[:PlannerEightY]->"
    "(i:PlannerEightSegmentPerson)){1,2} RETURN 1 AS matched"
)
NINE_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerNineSegmentPerson)-[:PlannerNineR]->"
    "(b:PlannerNineSegmentPerson)-[:PlannerNineS]->"
    "(c:PlannerNineSegmentPerson)-[:PlannerNineT]->"
    "(d:PlannerNineSegmentPerson)-[:PlannerNineU]->"
    "(e:PlannerNineSegmentPerson)-[:PlannerNineV]->"
    "(f:PlannerNineSegmentPerson)-[:PlannerNineW]->"
    "(g:PlannerNineSegmentPerson)-[:PlannerNineX]->"
    "(h:PlannerNineSegmentPerson)-[:PlannerNineY]->"
    "(i:PlannerNineSegmentPerson)-[:PlannerNineZ]->"
    "(j:PlannerNineSegmentPerson)){1,2} RETURN 1 AS matched"
)
TEN_SEGMENT_QPP_QUERY = (
    "MATCH ((a:PlannerTenSegmentPerson)-[ra:PlannerTenR]->"
    "(b:PlannerTenSegmentPerson)-[rb:PlannerTenS]->"
    "(c:PlannerTenSegmentPerson)-[rc:PlannerTenT]->"
    "(d:PlannerTenSegmentPerson)-[rd:PlannerTenU]->"
    "(e:PlannerTenSegmentPerson)-[re:PlannerTenV]->"
    "(f:PlannerTenSegmentPerson)-[rf:PlannerTenW]->"
    "(g:PlannerTenSegmentPerson)-[rg:PlannerTenX]->"
    "(h:PlannerTenSegmentPerson)-[rh:PlannerTenY]->"
    "(i:PlannerTenSegmentPerson)-[ri:PlannerTenZ]->"
    "(j:PlannerTenSegmentPerson)-[rj:PlannerTenAA]->"
    "(k:PlannerTenSegmentPerson)){1,2} "
    "RETURN size(ra), size(rb), size(rc), size(rd), size(re), "
    "size(rf), size(rg), size(rh), size(ri), size(rj)"
)
MULTI_INTERIOR_OPTIONAL_QUERY = (
    "MATCH (a:PlannerMultiInteriorPerson) WHERE a.age >= 20 "
    "MATCH (a)-[:PlannerMultiInteriorM]->(b) "
    "WITH a,b ORDER BY a.age LIMIT 100 "
    "OPTIONAL MATCH (:PlannerMultiInteriorRoot)-[:PlannerMultiInteriorS]->(a)"
    "-[:PlannerMultiInteriorM]->(b)-[:PlannerMultiInteriorR]->"
    "(:PlannerMultiInteriorTarget) RETURN a.age ORDER BY a.age"
)
OPTIONAL_JOIN_TERMINAL_QUERY = (
    "MATCH (t:PlannerJoinTopic) "
    "OPTIONAL MATCH (s:PlannerJoinScientist)-[:PlannerJoinAuthored]->"
    "(p:PlannerJoinPaper)-[:PlannerJoinAbout]->(t:PlannerJoinTopic) "
    "USING JOIN ON t RETURN t.name, s.name, p IS NULL ORDER BY t.name"
)
OPTIONAL_JOIN_INTERIOR_QUERY = (
    "MATCH (p:PlannerJoinPaper) "
    "OPTIONAL MATCH (s:PlannerJoinScientist)-[:PlannerJoinAuthored]->"
    "(p:PlannerJoinPaper)-[:PlannerJoinAbout]->(t:PlannerJoinTopic) "
    "USING JOIN ON p RETURN p.title, s.name, t.name ORDER BY p.title"
)
OPTIONAL_LABEL_UNION_JOIN_QUERY = (
    "MATCH (a:PlannerOptionalJoinA|PlannerOptionalJoinB) "
    "OPTIONAL MATCH (a)-[:PlannerOptionalJoinR]->(b:PlannerOptionalJoinTarget) "
    "USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name"
)
OPTIONAL_LABEL_INTERSECTION_JOIN_QUERY = (
    "MATCH (a:PlannerOptionalJoinA&PlannerOptionalJoinBoth) "
    "OPTIONAL MATCH (a)-[:PlannerOptionalJoinR]->(b:PlannerOptionalJoinTarget) "
    "USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name"
)
OPTIONAL_LABEL_SUBTRACTION_JOIN_QUERY = (
    "MATCH (a:PlannerOptionalJoinA&!PlannerOptionalJoinBoth) "
    "OPTIONAL MATCH (a)-[:PlannerOptionalJoinR]->(b:PlannerOptionalJoinTarget) "
    "USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name"
)
OPTIONAL_NON_ANCHOR_LABEL_UNION_JOIN_QUERY = (
    "MATCH (a:PlannerOptionalJoinSource) "
    "OPTIONAL MATCH (a)-[:PlannerOptionalJoinS]->(b:PlannerOptionalJoinA|PlannerOptionalJoinB) "
    "USING JOIN ON a RETURN a.name, b.name ORDER BY a.name, b.name"
)
OPTIONAL_NEGATED_LABEL_JOIN_QUERY = (
    "MATCH (a:!PlannerOptionalJoinB) "
    "OPTIONAL MATCH (a)-[:PlannerOptionalJoinR]->(b:PlannerOptionalJoinTarget) "
    "USING JOIN ON a RETURN count(a), count(b)"
)
OPTIONAL_QUANTIFIED_JOIN_START_QUERY = (
    "MATCH (s:PlannerPathPerson) OPTIONAL MATCH "
    "(s:PlannerPathPerson)-[r:PlannerPathEdge]->{1,2}(e:PlannerPathPerson) "
    "USING JOIN ON s RETURN s.name, e.name, size(r) ORDER BY s.name, e.name"
)
OPTIONAL_QUANTIFIED_JOIN_TERMINAL_QUERY = (
    "MATCH (e:PlannerPathPerson) OPTIONAL MATCH "
    "(s:PlannerPathPerson)-[r:PlannerPathEdge]->{1,2}(e:PlannerPathPerson) "
    "USING JOIN ON e RETURN e.name, s.name, size(r) ORDER BY e.name, s.name"
)


def clear_fixture(driver: Any, database: str) -> None:
    with driver.session(database=database) as session:
        session.run("MATCH (n:PlannerMembershipPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerUnitInterval) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeRecord) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeSkewRecord) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeThreeRecord) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeThreeSkewRecord) DETACH DELETE n").consume()
        # Clean remnants from earlier planner-corpus revisions that used an
        # isolated high-cardinality fixture before switching to the shared
        # composite-record data set.
        session.run("MATCH (n:PlannerOrderedCompositeRecord) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeStart) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCompositeTarget) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMembershipStart) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMembershipTarget) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCorrelatedStart) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerCorrelatedEnd) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerLabelA) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerLabelB) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerLabelC) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerPathPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMultiInteriorPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMultiInteriorRoot) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMultiInteriorCompanion) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMultiInteriorTarget) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerMixedPathPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerThreeSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerFourSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerFiveSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerSixSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerSevenSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerEightSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerNineSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerTenSegmentPerson) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerQPPBoundaryAnchor) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerQPPBoundaryEnd) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerQPPChainStart) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerQPPChainMiddle) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerQPPChainEnd) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerJoinTopic) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerJoinPaper) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerJoinScientist) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerOptionalJoinA) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerOptionalJoinB) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerOptionalJoinSource) DETACH DELETE n").consume()
        session.run("MATCH (n:PlannerOptionalJoinTarget) DETACH DELETE n").consume()


def prepare(driver: Any, database: str) -> None:
    clear_fixture(driver, database)
    with driver.session(database=database) as session:
        remaining = session.run("MATCH (n) RETURN count(n) AS count").single()["count"]
        if remaining:
            raise RuntimeError(
                "planner parity requires isolated test databases; "
                f"{remaining} non-fixture nodes remain after planner fixture cleanup"
            )
        session.run(
            "UNWIND range(1,1000) AS i "
            "CREATE (:PlannerMembershipPerson {id: i, grp: (i - 1) % 10})"
        ).consume()
        session.run(
            "UNWIND [-1.0, -0.5, 0.0, 0.5, 1.0] AS value "
            "CREATE (:PlannerUnitInterval {value: value})"
        ).consume()
        session.run(
            "UNWIND range(0,999) AS i "
            "CREATE (:PlannerCompositeRecord {tenant: CASE WHEN i >= 900 THEN 'wanted' ELSE 'other' END, "
            "score: i % 100, seq: i})"
        ).consume()
        session.run(
            "UNWIND range(0,999) AS i "
            "CREATE (:PlannerCompositeSkewRecord {tenant: CASE WHEN i >= 900 THEN 'wanted' ELSE 'other' END, "
            "score: CASE WHEN i >= 900 THEN 50 ELSE i % 100 END, seq: i})"
        ).consume()
        session.run(
            "UNWIND range(0,999) AS i "
            "CREATE (:PlannerCompositeThreeRecord {tenant: CASE WHEN i >= 900 THEN 'wanted' ELSE 'other' END, "
            "region: i % 5, score: i % 100, seq: i})"
        ).consume()
        session.run(
            "UNWIND range(0,999) AS i "
            "CREATE (:PlannerCompositeThreeSkewRecord {tenant: CASE WHEN i >= 900 THEN 'wanted' ELSE 'other' END, "
            "region: CASE WHEN i >= 990 THEN 0 ELSE 1 END, "
            "score: CASE WHEN i >= 990 THEN 50 ELSE i % 100 END, seq: i})"
        ).consume()
        session.run(
            "CREATE (s:PlannerCompositeStart {id: 1}), (t:PlannerCompositeTarget {id: 1}) "
            "WITH s, t UNWIND range(0,999) AS i "
            "CREATE (s)-[:PlannerCompositeEdge {tenant: CASE WHEN i >= 900 THEN 'wanted' ELSE 'other' END, "
            "score: i % 100, seq: i}]->(t)"
        ).consume()
        session.run(
            "CREATE (s:PlannerMembershipStart {name: 'start'}) "
            "WITH s UNWIND range(1,40) AS i "
            "CREATE (s)-[:PlannerMembershipEdge {score: i}]->"
            "(:PlannerMembershipTarget {id: i})"
        ).consume()
        session.run(
            "MATCH (s:PlannerMembershipStart), (t:PlannerMembershipTarget {id: 1}) "
            "UNWIND range(1,20) AS i CREATE (s)-[:PlannerMembershipOther]->(t)"
        ).consume()
        session.run(
            "UNWIND range(1,100) AS i "
            "CREATE (:PlannerLabelA:PlannerLabelB {id: i})"
        ).consume()
        session.run(
            "UNWIND range(1,400) AS i "
            "CREATE (:PlannerLabelA {id: 100 + i})"
        ).consume()
        session.run(
            "UNWIND range(1,200) AS i "
            "CREATE (:PlannerLabelB {id: 500 + i})"
        ).consume()
        session.run(
            "UNWIND range(1,300) AS i "
            "CREATE (:PlannerLabelC {id: 700 + i})"
        ).consume()
        session.run(
            "CREATE (a:PlannerPathPerson:PlannerPathAnchor {name: 'a'}), "
            "(b:PlannerPathPerson {name: 'b'}), "
            "(c:PlannerPathPerson {name: 'c'}), "
            "(d:PlannerPathPerson {name: 'd'}) "
            "CREATE (a)-[:PlannerPathEdge]->(b), "
            "(a)-[:PlannerPathEdge]->(c), "
            "(b)-[:PlannerPathEdge]->(d), "
            "(c)-[:PlannerPathEdge]->(d)"
        ).consume()
        session.run(
            "CREATE (:PlannerJoinScientist {name: 'Ada'})-[:PlannerJoinAuthored]->"
            "(:PlannerJoinPaper {title: 'Logic'})-[:PlannerJoinAbout]->"
            "(:PlannerJoinTopic {name: 'Computing'}), "
            "(:PlannerJoinScientist {name: 'Grace'})-[:PlannerJoinAuthored]->"
            "(:PlannerJoinPaper {title: 'Compiler'})-[:PlannerJoinAbout]->"
            "(:PlannerJoinTopic {name: 'Language'}), "
            "(:PlannerJoinPaper {title: 'Unmatched'}), "
            "(:PlannerJoinTopic {name: 'Unmatched'})"
        ).consume()
        session.run(
            "CREATE (a:PlannerOptionalJoinA:PlannerOptionalJoinBoth {name: 'both'}), "
            "(:PlannerOptionalJoinA {name: 'a-only'}), "
            "(:PlannerOptionalJoinB {name: 'b-only'}), "
            "(a)-[:PlannerOptionalJoinR]->(:PlannerOptionalJoinTarget {name: 'matched'}), "
            "(source:PlannerOptionalJoinSource {name: 'source'}), "
            "(:PlannerOptionalJoinSource {name: 'unmatched'}), "
            "(source)-[:PlannerOptionalJoinS]->(:PlannerOptionalJoinA {name: 'source-target'})"
        ).consume()
        session.run(
            "CREATE (:PlannerMultiInteriorRoot), "
            "(:PlannerMultiInteriorPerson {age: 20}), "
            "(:PlannerMultiInteriorPerson {age: 30}), "
            "(:PlannerMultiInteriorPerson {age: 40}), "
            "(:PlannerMultiInteriorPerson {age: 25})"
        ).consume()
        session.run(
            "MATCH (a:PlannerMultiInteriorPerson) "
            "CREATE (a)-[:PlannerMultiInteriorM]->(:PlannerMultiInteriorCompanion)"
        ).consume()
        session.run(
            "MATCH (a:PlannerMultiInteriorPerson), (root:PlannerMultiInteriorRoot) "
            "WHERE a.age IN [20, 30, 40] CREATE (root)-[:PlannerMultiInteriorS]->(a)"
        ).consume()
        session.run(
            "MATCH (a:PlannerMultiInteriorPerson)-[:PlannerMultiInteriorM]->(b) "
            "WHERE a.age IN [20, 30, 40] "
            "CREATE (b)-[:PlannerMultiInteriorR]->(:PlannerMultiInteriorTarget), "
            "(b)-[:PlannerMultiInteriorR]->(:PlannerMultiInteriorTarget)"
        ).consume()
        session.run(
            "CREATE (a:PlannerMixedPathPerson), (b:PlannerMixedPathPerson), "
            "(c:PlannerMixedPathPerson) "
            "CREATE (a)-[:PlannerMixedPathR]->(b), "
            "(b)-[:PlannerMixedPathS]->(c)"
        ).consume()
        session.run(
            "CREATE (a:PlannerThreeSegmentPerson), (b:PlannerThreeSegmentPerson), "
            "(c:PlannerThreeSegmentPerson), (d:PlannerThreeSegmentPerson) "
            "CREATE (a)-[:PlannerThreeR]->(b), "
            "(b)-[:PlannerThreeS]->(c), (c)-[:PlannerThreeT]->(d)"
        ).consume()
        session.run(
            "UNWIND range(0,8) AS i "
            "CREATE (:PlannerFourSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "R", "S", "T", "U")):
            session.run(
                "MATCH (a:PlannerFourSegmentPerson {seq: $source}), "
                "(b:PlannerFourSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerFour{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,10) AS i CREATE (:PlannerFiveSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "R", "S", "T", "U", "V")):
            session.run(
                "MATCH (a:PlannerFiveSegmentPerson {seq: $source}), "
                "(b:PlannerFiveSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerFive{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,12) AS i CREATE (:PlannerSixSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "W") * 2):
            session.run(
                "MATCH (a:PlannerSixSegmentPerson {seq: $source}), "
                "(b:PlannerSixSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerSix{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,14) AS i CREATE (:PlannerSevenSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "W", "X") * 2):
            session.run(
                "MATCH (a:PlannerSevenSegmentPerson {seq: $source}), "
                "(b:PlannerSevenSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerSeven{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,16) AS i CREATE (:PlannerEightSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "W", "X", "Y") * 2):
            session.run(
                "MATCH (a:PlannerEightSegmentPerson {seq: $source}), "
                "(b:PlannerEightSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerEight{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,18) AS i CREATE (:PlannerNineSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "W", "X", "Y", "Z") * 2):
            session.run(
                "MATCH (a:PlannerNineSegmentPerson {seq: $source}), "
                "(b:PlannerNineSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerNine{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,20) AS i CREATE (:PlannerTenSegmentPerson {seq: i})"
        ).consume()
        for index, relationship_type in enumerate(("R", "S", "T", "U", "V", "W", "X", "Y", "Z", "AA") * 2):
            session.run(
                "MATCH (a:PlannerTenSegmentPerson {seq: $source}), "
                "(b:PlannerTenSegmentPerson {seq: $target}) "
                f"CREATE (a)-[:PlannerTen{relationship_type}]->(b)",
                {"source": index, "target": index + 1},
            ).consume()
        session.run(
            "UNWIND range(0,11) AS i "
            "CREATE (:PlannerQPPBoundaryAnchor {id: i})"
        ).consume()
        session.run(
            "UNWIND range(0,11) AS i UNWIND range(0,19) AS j "
            "MATCH (anchor:PlannerQPPBoundaryAnchor {id: i}) "
            "CREATE (anchor)-[:PlannerQPPBoundaryCommon]->"
            "(:PlannerQPPBoundaryEnd {id: i * 20 + j})"
        ).consume()
        session.run(
            "UNWIND range(0,11) AS i "
            "CREATE (a:PlannerQPPChainStart {id: i}), "
            "(b:PlannerQPPChainMiddle {id: i}), "
            "(c:PlannerQPPChainEnd {id: i}) "
            "CREATE (a)-[:PlannerQPPChainR]->(b)-[:PlannerQPPChainS]->(c)"
        ).consume()
        session.run(
            "CREATE (a:PlannerCorrelatedStart), (b:PlannerCorrelatedStart), "
            "(x:PlannerCorrelatedEnd), (y:PlannerCorrelatedEnd) "
            "CREATE (a)-[:PlannerCorrelatedEdge]->(x)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_membership_id IF NOT EXISTS "
            "FOR (n:PlannerMembershipPerson) ON (n.id)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_membership_grp IF NOT EXISTS "
            "FOR (n:PlannerMembershipPerson) ON (n.grp)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_unit_interval_value IF NOT EXISTS "
            "FOR (n:PlannerUnitInterval) ON (n.value)"
        ).consume()
        session.run(
            "DROP INDEX planner_composite_node IF EXISTS"
        ).consume()
        session.run(
            "DROP INDEX planner_composite_ordered_node IF EXISTS"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_node IF NOT EXISTS "
            "FOR (n:PlannerCompositeRecord) ON (n.tenant, n.score)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_ordered_node IF NOT EXISTS "
            "FOR (n:PlannerCompositeRecord) ON (n.score, n.seq)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_skew_node IF NOT EXISTS "
            "FOR (n:PlannerCompositeSkewRecord) ON (n.tenant, n.score)"
        ).consume()
        session.run("DROP INDEX planner_composite_three_node IF EXISTS").consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_three_node IF NOT EXISTS "
            "FOR (n:PlannerCompositeThreeRecord) ON (n.tenant, n.region, n.score)"
        ).consume()
        session.run("DROP INDEX planner_composite_three_skew_node IF EXISTS").consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_three_skew_node IF NOT EXISTS "
            "FOR (n:PlannerCompositeThreeSkewRecord) ON (n.tenant, n.region, n.score)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_composite_relationship IF NOT EXISTS "
            "FOR ()-[r:PlannerCompositeEdge]-() ON (r.tenant, r.score)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_membership_score IF NOT EXISTS "
            "FOR ()-[r:PlannerMembershipEdge]-() ON (r.score)"
        ).consume()
        session.run(
            "CREATE RANGE INDEX planner_multi_interior_age IF NOT EXISTS "
            "FOR (n:PlannerMultiInteriorPerson) ON (n.age)"
        ).consume()
        session.run("CALL db.awaitIndexes(300)").consume()


def operators(plan: Any):
    yield plan
    children = plan.get("children", ()) if isinstance(plan, dict) else plan.children
    for child in children:
        yield from operators(child)


def plan_operator_type(plan: Any) -> str | None:
    if isinstance(plan, dict):
        operator_type = plan.get("operatorType") or plan.get("operator_type")
    else:
        operator_type = plan.operator_type
    return operator_type.split("@", 1)[0] if operator_type else None


def estimated_rows(plan: Any) -> Any:
    if isinstance(plan, dict):
        arguments = plan.get("args", plan.get("arguments", {}))
        return arguments.get("EstimatedRows", arguments.get("estimatedRows", plan.get("estimatedRows")))
    return plan.arguments.get("EstimatedRows")


def is_operator(plan: Any, expected: str) -> bool:
    actual = (plan_operator_type(plan) or "").split("@", 1)[0]
    if expected == "NodeIndexSeek":
        return actual in {"NodeIndexSeek", "NodeIndexSeekByRange"}
    if expected == "RelationshipIndexSeek":
        return actual in {
            "RelationshipIndexSeek",
            "DirectedRelationshipIndexSeek",
            "DirectedRelationshipIndexSeekByRange",
            "UndirectedRelationshipIndexSeek",
            "UndirectedRelationshipIndexSeekByRange",
        }
    return actual == expected


def seek_estimate(driver: Any, database: str, query: str, operator_type: str) -> float:
    with driver.session(database=database) as session:
        summary = session.run("EXPLAIN " + query).consume()
    matches = [
        estimated_rows(operator)
        for operator in operators(summary.plan)
        if is_operator(operator, operator_type)
    ]
    if len(matches) != 1 or matches[0] is None:
        raise AssertionError(
            f"expected one {operator_type} for {query!r}, got {matches!r}; plan={summary.plan!r}"
        )
    return float(matches[0])


def query_estimate(driver: Any, database: str, query: str) -> float:
    with driver.session(database=database) as session:
        summary = session.run("EXPLAIN " + query).consume()
    rows = estimated_rows(summary.plan)
    if rows is None:
        raise AssertionError(f"plan has no EstimatedRows for {query!r}: {summary.plan!r}")
    return float(rows)


def query_rows(driver: Any, database: str, query: str) -> list[tuple[Any, ...]]:
    with driver.session(database=database) as session:
        rows = [tuple(record.values()) for record in session.run(query)]
    return sorted(rows, key=repr)


def operator_estimate(driver: Any, database: str, query: str, expected: str) -> float:
    with driver.session(database=database) as session:
        plan = session.run("EXPLAIN " + query).consume().plan
    matches = [
        estimated_rows(operator)
        for operator in operators(plan)
        if is_operator(operator, expected)
    ]
    if len(matches) != 1 or matches[0] is None:
        raise AssertionError(
            f"expected one {expected} for {query!r}, got {matches!r}; plan={plan!r}"
        )
    return float(matches[0])


def query_operator_types(driver: Any, database: str, query: str) -> list[str]:
    with driver.session(database=database) as session:
        summary = session.run("EXPLAIN " + query).consume()
    return [operator_type for operator in operators(summary.plan) if (operator_type := plan_operator_type(operator))]


def explain_operator_tree(driver: Any, database: str, query: str):
    with driver.session(database=database) as session:
        root = session.run("EXPLAIN " + query).consume().plan

    def shape(operator: Any):
        operator_type = plan_operator_type(operator)
        arguments = operator.get("args", operator.get("arguments", {})) if isinstance(operator, dict) else operator.arguments
        details = arguments.get("Details", arguments.get("details"))
        children = operator.get("children", ()) if isinstance(operator, dict) else operator.children
        return (operator_type, details, tuple(shape(child) for child in children))

    return shape(root)


def explain_estimate_tree(driver: Any, database: str, query: str):
    with driver.session(database=database) as session:
        root = session.run("EXPLAIN " + query).consume().plan

    def shape(operator: Any):
        operator_type = plan_operator_type(operator)
        estimate = estimated_rows(operator)
        children = operator.get("children", ()) if isinstance(operator, dict) else operator.children
        return (operator_type, estimate, tuple(shape(child) for child in children))

    return shape(root)


def profile_operator_metrics(driver: Any, database: str, query: str) -> list[tuple[str, int, int]]:
    with driver.session(database=database) as session:
        result = session.run("PROFILE " + query)
        list(result)
        profile = result.consume().profile
    metrics = []
    for operator in operators(profile):
        operator_type = plan_operator_type(operator)
        if not operator_type:
            continue
        rows, hits = operator.get("rows"), operator.get("dbHits")
        if rows is None or hits is None:
            raise AssertionError(f"PROFILE omitted rows/dbHits for {operator_type}: {operator!r}")
        metrics.append((operator_type, int(rows), int(hits)))
    return metrics


def profile_expansion_metrics(driver: Any, database: str, query: str) -> list[tuple[str, Any, Any]]:
    with driver.session(database=database) as session:
        result = session.run("PROFILE " + query)
        list(result)
        profile = result.consume().profile
    metrics = []
    for operator in operators(profile):
        operator_type = plan_operator_type(operator)
        if operator_type and operator_type.startswith(("VarLengthExpand", "Repeat")):
            metrics.append((operator_type, operator.get("rows"), operator.get("dbHits")))
    return metrics


def label_statistics(driver: Any, database: str) -> tuple[float, float, float, float, float]:
    with driver.session(database=database) as session:
        population = session.run("MATCH (n) RETURN count(n) AS count").single()["count"]
        label_a = session.run(
            "MATCH (n:PlannerLabelA) RETURN count(n) AS count"
        ).single()["count"]
        label_b = session.run(
            "MATCH (n:PlannerLabelB) RETURN count(n) AS count"
        ).single()["count"]
    population = max(float(population), 10.0)
    label_a = min(population, max(float(label_a), 10.0))
    label_b = min(population, max(float(label_b), 10.0))
    intersection = label_a * label_b / population
    union = label_a + label_b - intersection
    return population, label_a, label_b, intersection, union


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--neo4j", required=True)
    parser.add_argument("--gql", required=True)
    parser.add_argument(
        "--neo4j-database",
        default="neo4j",
        help="isolated disposable Neo4j test database; planner fixture labels are cleared and recreated",
    )
    parser.add_argument(
        "--gql-database",
        default=None,
        help="optional GrafQLite database name; omit to use the standalone endpoint's default single-file database",
    )
    parser.add_argument("--user", default="neo4j")
    parser.add_argument("--password", default="password")
    parser.add_argument("--profile-only", action="store_true", help="compare label PROFILE rows/dbHits and skip planner estimates")
    args = parser.parse_args()
    auth = (args.user, args.password)
    neo = GraphDatabase.driver(args.neo4j, auth=auth)
    gql = GraphDatabase.driver(args.gql, auth=auth)
    cases = [
        ("node IN, unique values", "MATCH (p:PlannerMembershipPerson) WHERE p.id IN [42,43] RETURN p.id", "NodeIndexSeek", 1000 * (1 - math.pow(999 / 1000, 10))),
        ("node OR, unique values", "MATCH (p:PlannerMembershipPerson) WHERE p.id = 42 OR p.id = 43 RETURN p.id", "NodeIndexSeek", 1000 * (1 - math.pow(999 / 1000, 2))),
        ("node IN, repeated values", "MATCH (p:PlannerMembershipPerson) WHERE p.grp IN [1,2] RETURN p.id", "NodeIndexSeek", 1000 * (1 - math.pow(9 / 10, 10))),
        ("node OR, repeated values", "MATCH (p:PlannerMembershipPerson) WHERE p.grp = 1 OR p.grp = 2 RETURN p.id", "NodeIndexSeek", 1000 * (1 - math.pow(9 / 10, 2))),
        ("relationship IN", "MATCH ()-[r:PlannerMembershipEdge]->() WHERE r.score IN [1,3] RETURN r.score", "RelationshipIndexSeek", 40 * (1 - math.pow(39 / 40, 10))),
        ("node range, strict single bound", "MATCH (p:PlannerMembershipPerson) WHERE p.id > 500 RETURN p.id", "NodeIndexSeek", 1000 * (1 - 1 / 1000) * 0.03),
        ("node range, inclusive single bound", "MATCH (p:PlannerMembershipPerson) WHERE p.id >= 500 RETURN p.id", "NodeIndexSeek", 1000 * (1 - 1 / 1000) * 0.03 + 1),
        ("node range, two strict bounds", "MATCH (p:PlannerMembershipPerson) WHERE p.id > 100 AND p.id < 900 RETURN p.id", "NodeIndexSeek", 1000 * (1 - 1 / 1000) * 0.03 / 2),
        ("relationship range, inclusive bound", "MATCH ()-[r:PlannerMembershipEdge]->() WHERE r.score >= 36 RETURN r.score", "RelationshipIndexSeek", 40 * (1 - 1 / 40) * 0.03 + 1),
    ]
    label_cases = [
        ("two-label intersection", "MATCH (n:PlannerLabelA:PlannerLabelB) RETURN n.id", 1),
        ("label-expression union", "MATCH (n:PlannerLabelA|PlannerLabelB) RETURN n.id", 2),
        ("duplicate label-expression intersection", "MATCH (n:PlannerLabelA&PlannerLabelA) RETURN n.id", 3),
        ("duplicate label-expression union", "MATCH (n:PlannerLabelA|PlannerLabelA) RETURN n.id", 3),
        ("nested intersection duplicate", "MATCH (n:(PlannerLabelA&PlannerLabelB)&PlannerLabelA) RETURN n.id", 1),
        ("nested union duplicate", "MATCH (n:(PlannerLabelA|PlannerLabelB)|PlannerLabelA) RETURN n.id", 2),
        ("repeated intersection subtree", "MATCH (n:(PlannerLabelA&PlannerLabelB)&(PlannerLabelA&PlannerLabelB)) RETURN n.id", 1),
        ("repeated union subtree", "MATCH (n:(PlannerLabelA|PlannerLabelB)|(PlannerLabelA|PlannerLabelB)) RETURN n.id", 2),
    ]
    label_expression_filter_cases = [
        (
            "label-expression union with property-map equality",
            "MATCH (n:PlannerLabelA|PlannerLabelB {id: 42}) RETURN n",
            0.05,
        ),
        (
            "label-expression union with inline equality",
            "MATCH (n:PlannerLabelA|PlannerLabelB WHERE n.id = 42) RETURN n",
            0.05,
        ),
    ]
    composite_prefix_cases = [
        (
            "composite node index requires trailing predicate",
            "MATCH (n:PlannerCompositeRecord) WHERE n.tenant = 'wanted' RETURN n.seq",
        ),
        (
            "composite relationship index requires trailing predicate",
            "MATCH ()-[r:PlannerCompositeEdge]->() WHERE r.tenant = 'wanted' RETURN r.seq",
        ),
    ]
    label_filter_cases = [
        ("WHERE positive label", "MATCH (n) WHERE n:PlannerLabelA RETURN n", "a"),
        ("WHERE duplicate label conjunction", "MATCH (n) WHERE n:PlannerLabelA AND n:PlannerLabelA RETURN n", "a"),
        ("WHERE duplicate label disjunction", "MATCH (n) WHERE n:PlannerLabelA OR n:PlannerLabelA RETURN n", "a"),
        ("WHERE negated label", "MATCH (n) WHERE NOT n:PlannerLabelA RETURN n", "not_a"),
        ("WHERE label conjunction", "MATCH (n) WHERE n:PlannerLabelA AND n:PlannerLabelB RETURN n", "intersection"),
        ("WHERE label disjunction", "MATCH (n) WHERE n:PlannerLabelA OR n:PlannerLabelB RETURN n", "union"),
        ("WHERE mixed label and property", "MATCH (n) WHERE n:PlannerLabelA AND n.id > 0 RETURN n", "mixed_a"),
        ("WHERE mixed negated label and property", "MATCH (n) WHERE NOT n:PlannerLabelA AND n.id > 0 RETURN n", "mixed_not_a"),
        ("WHERE mixed negated and positive labels with property", "MATCH (n) WHERE NOT n:PlannerLabelA AND n:PlannerLabelB AND n.id > 0 RETURN n", "mixed_not_a_b"),
        ("WHERE mixed label OR range predicate", "MATCH (n) WHERE n:PlannerLabelA OR n.id > 0 RETURN n", "or_a_range"),
        ("WHERE mixed negated label OR range predicate", "MATCH (n) WHERE NOT n:PlannerLabelA OR n.id > 0 RETURN n", "or_not_a_range"),
        ("WHERE mixed label disjunction OR range predicate", "MATCH (n) WHERE n:PlannerLabelA OR n:PlannerLabelB OR n.id > 0 RETURN n", "or_a_b_range"),
        ("WHERE mixed label OR equality predicate", "MATCH (n) WHERE n:PlannerLabelA OR n.id = 42 RETURN n", "or_a_equality"),
        ("WHERE label disjunction AND range predicate", "MATCH (n) WHERE (n:PlannerLabelA OR n:PlannerLabelB) AND n.id > 0 RETURN n", "and_union_range"),
    ]
    relationship_type_cases = [
        ("WHERE positive relationship type", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge RETURN r"),
        ("WHERE positive second relationship type", "MATCH ()-[r]-() WHERE r:PlannerMembershipOther RETURN r"),
        ("WHERE negated relationship type", "MATCH ()-[r]-() WHERE NOT r:PlannerMembershipEdge RETURN r"),
        ("WHERE relationship type disjunction", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge OR r:PlannerMembershipOther RETURN r"),
    ]
    failures = 0
    try:
        # Use only the explicitly configured databases. In particular, the
        # GrafQLite endpoint may be a single standalone .gqlite file and must
        # not need CREATE/DROP DATABASE or a shared catalog for this gate.
        prepare(neo, args.neo4j_database)
        prepare(gql, args.gql_database)
        multi_anchor_expected = [(20,), (20,), (25,), (30,), (30,), (40,), (40,)]
        neo_multi_anchor_rows = query_rows(neo, args.neo4j_database, MULTI_INTERIOR_OPTIONAL_QUERY)
        gql_multi_anchor_rows = query_rows(gql, args.gql_database, MULTI_INTERIOR_OPTIONAL_QUERY)
        neo_multi_anchor_operators = query_operator_types(
            neo, args.neo4j_database, MULTI_INTERIOR_OPTIONAL_QUERY
        )
        gql_multi_anchor_operators = query_operator_types(
            gql, args.gql_database, MULTI_INTERIOR_OPTIONAL_QUERY
        )
        required_multi_anchor_operators = {"Apply", "Optional", "Argument", "Expand(Into)"}
        if neo_multi_anchor_rows != multi_anchor_expected or gql_multi_anchor_rows != neo_multi_anchor_rows:
            print(
                "FAIL optional multi-interior-anchor rows: "
                f"expected={multi_anchor_expected!r} Neo4j={neo_multi_anchor_rows!r} "
                f"GrafQLite={gql_multi_anchor_rows!r}"
            )
            failures += 1
        elif not required_multi_anchor_operators.issubset(neo_multi_anchor_operators) or not required_multi_anchor_operators.issubset(gql_multi_anchor_operators):
            print(
                "FAIL optional multi-interior-anchor plan shape: "
                f"required={sorted(required_multi_anchor_operators)!r} "
                f"Neo4j={neo_multi_anchor_operators!r} GrafQLite={gql_multi_anchor_operators!r}"
            )
            failures += 1
        elif "Sort" in neo_multi_anchor_operators or "Sort" in gql_multi_anchor_operators:
            print(
                "FAIL optional multi-interior-anchor retained Sort: "
                f"Neo4j={neo_multi_anchor_operators!r} GrafQLite={gql_multi_anchor_operators!r}"
            )
            failures += 1
        else:
            print(
                "PASS optional multi-interior-anchor rows/order/apply shape: "
                f"rows={neo_multi_anchor_rows!r}; Neo4j={neo_multi_anchor_operators!r}; "
                f"GrafQLite={gql_multi_anchor_operators!r}"
            )
        neo_multi_anchor_profile = profile_operator_metrics(
            neo, args.neo4j_database, MULTI_INTERIOR_OPTIONAL_QUERY
        )
        gql_multi_anchor_profile = profile_operator_metrics(
            gql, args.gql_database, MULTI_INTERIOR_OPTIONAL_QUERY
        )
        neo_multi_anchor_shape = [(operator, rows) for operator, rows, _ in neo_multi_anchor_profile]
        gql_multi_anchor_shape = [(operator, rows) for operator, rows, _ in gql_multi_anchor_profile]
        if neo_multi_anchor_shape != gql_multi_anchor_shape:
            print(
                "FAIL optional multi-interior-anchor PROFILE operator/row parity: "
                f"Neo4j={neo_multi_anchor_shape!r}; GrafQLite={gql_multi_anchor_shape!r}"
            )
            failures += 1
        elif neo_multi_anchor_profile != gql_multi_anchor_profile:
            print(
                "PARTIAL optional multi-interior-anchor PROFILE dbHits (engine-local diagnostic): "
                f"Neo4j={neo_multi_anchor_profile!r}; GrafQLite={gql_multi_anchor_profile!r}"
            )
        else:
            print(f"PASS optional multi-interior-anchor PROFILE operator/row/dbHits: {gql_multi_anchor_profile!r}")
        for name, query in composite_prefix_cases:
            neo_rows = query_rows(neo, args.neo4j_database, query)
            gql_rows = query_rows(gql, args.gql_database, query)
            neo_tree = query_operator_types(neo, args.neo4j_database, query)
            gql_tree = query_operator_types(gql, args.gql_database, query)
            if neo_rows != gql_rows or neo_tree != gql_tree:
                print(
                    f"FAIL {name}: rows/plan differ: Neo4j={neo_rows!r}/{neo_tree!r}; "
                    f"GrafQLite={gql_rows!r}/{gql_tree!r}"
                )
                failures += 1
            else:
                print(f"PASS {name}: rows={len(gql_rows)}, {' > '.join(gql_tree)}")
        if args.profile_only:
            profile_cases = [
                ("PROFILE label scan/projection", "MATCH (n:PlannerLabelA) RETURN n.id"),
                ("PROFILE two-label pattern scan/filter", "MATCH (n:PlannerLabelA:PlannerLabelB) RETURN n.id"),
                ("PROFILE grouped aggregation over label scan", "MATCH (n:PlannerMembershipPerson) RETURN n.grp, count(*) ORDER BY n.grp"),
                ("PROFILE DISTINCT over label scan", "MATCH (n:PlannerMembershipPerson) RETURN DISTINCT n.grp ORDER BY n.grp"),
                ("PROFILE aggregation after ordered projection", "MATCH (n:PlannerMembershipPerson) WITH n.grp AS grp ORDER BY grp RETURN count(*)"),
                ("PROFILE ordered range seek with LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id ORDER BY n.id DESC LIMIT 5"),
                ("PROFILE ordered range WITH LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 WITH n.id AS id ORDER BY id DESC LIMIT 5 RETURN id"),
                ("PROFILE ordered range seek without LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id ORDER BY n.id DESC"),
                ("PROFILE asin ordered by unit-interval range index", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -1 AND n.value <= 1 RETURN asin(n.value) AS value ORDER BY value"),
                ("PROFILE acos reverse-ordered by unit-interval range index", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -1 AND n.value <= 1 RETURN acos(n.value) AS value ORDER BY value DESC"),
                ("PROFILE asin order outside proven domain", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -2 AND n.value <= 2 RETURN asin(n.value) AS value ORDER BY value"),
                ("PROFILE range seek without ORDER", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id"),
                ("PROFILE relationship range seek", "MATCH ()-[r:PlannerMembershipEdge]->() WHERE r.score >= 36 RETURN r.score"),
                ("PROFILE composite node range seek with two bounds", "MATCH (n:PlannerCompositeRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 RETURN n.seq"),
                ("PROFILE correlated skewed composite node range", "MATCH (n:PlannerCompositeSkewRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 RETURN n.seq"),
                ("PROFILE composite relationship range seek with two bounds", "MATCH ()-[r:PlannerCompositeEdge]->() WHERE r.tenant = 'wanted' AND r.score >= 40 AND r.score <= 60 RETURN r.seq"),
                ("PROFILE composite node range seek with one bound", "MATCH (n:PlannerCompositeRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 RETURN n.seq"),
                ("PROFILE composite relationship range seek with one bound", "MATCH ()-[r:PlannerCompositeEdge]->() WHERE r.tenant = 'wanted' AND r.score >= 40 RETURN r.seq"),
                ("PROFILE constant projection", "MATCH (n:PlannerPathPerson) RETURN 1 AS matched"),
                ("PROFILE fixed relationship expansion", "MATCH (a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson) RETURN 1 AS matched"),
                ("PROFILE selective fixed Expand(All)", "MATCH (a:PlannerPathAnchor)-[:PlannerPathEdge]->(b:PlannerPathPerson) RETURN 1 AS matched"),
                ("PROFILE one-hop quantified path branch", "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson)){1,2} RETURN 1 AS matched"),
                ("PROFILE two-hop quantified path branches", "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson)-[:PlannerPathEdge]->(c:PlannerPathPerson)){1,2} RETURN 1 AS matched"),
                ("PROFILE mixed-type quantified path branches", "MATCH ((a:PlannerMixedPathPerson)-[:PlannerMixedPathR]->(b:PlannerMixedPathPerson)-[:PlannerMixedPathS]->(c:PlannerMixedPathPerson)){1,2} RETURN 1 AS matched"),
                ("PROFILE three-segment mixed-type quantified path", "MATCH ((a:PlannerThreeSegmentPerson)-[:PlannerThreeR]->(b:PlannerThreeSegmentPerson)-[:PlannerThreeS]->(c:PlannerThreeSegmentPerson)-[:PlannerThreeT]->(d:PlannerThreeSegmentPerson)){1,2} RETURN 1 AS matched"),
                ("PROFILE four-segment mixed-type quantified path", FOUR_SEGMENT_QPP_QUERY),
                ("PROFILE five-segment mixed-type quantified path", FIVE_SEGMENT_QPP_QUERY),
                ("PROFILE six-segment mixed-type quantified path", SIX_SEGMENT_QPP_QUERY),
                ("PROFILE seven-segment mixed-type quantified path", SEVEN_SEGMENT_QPP_QUERY),
                ("PROFILE eight-segment mixed-type quantified path", EIGHT_SEGMENT_QPP_QUERY),
                ("PROFILE nine-segment mixed-type quantified path", NINE_SEGMENT_QPP_QUERY),
                ("PROFILE ten-segment mixed-type quantified path", TEN_SEGMENT_QPP_QUERY),
                ("PROFILE independent scalar properties", "MATCH (a:PlannerLabelA) MATCH (b:PlannerLabelB) RETURN a.id, b.id"),
                ("PROFILE label scan/filter/property reuse", "MATCH (n) WHERE n:PlannerLabelA AND n.id > 0 RETURN n.id"),
                ("PROFILE label intersection", "MATCH (n) WHERE n:PlannerLabelA AND n:PlannerLabelB RETURN count(n) AS count"),
                ("PROFILE label union", "MATCH (n) WHERE n:PlannerLabelA OR n:PlannerLabelB RETURN count(n) AS count"),
                ("PROFILE label-expression intersection scan", "MATCH (n:PlannerLabelA&PlannerLabelB) RETURN n.id"),
                ("PROFILE label-expression union scan", "MATCH (n:PlannerLabelA|PlannerLabelB) RETURN n.id"),
                ("PROFILE label-expression union property-map filter", "MATCH (n:PlannerLabelA|PlannerLabelB {id: 42}) RETURN n.id"),
                ("PROFILE label-expression union inline filter", "MATCH (n:PlannerLabelA|PlannerLabelB WHERE n.id = 42) RETURN n.id"),
                ("PROFILE label subtraction", "MATCH (n) WHERE NOT n:PlannerLabelA AND n:PlannerLabelB AND n.id > 0 RETURN count(n) AS count"),
                ("PROFILE relationship type scan", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge RETURN count(r) AS count"),
                ("PROFILE relationship type union scan", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge OR r:PlannerMembershipOther RETURN count(r) AS count"),
                ("PROFILE relationship type filter", "MATCH ()-[r]-() WHERE NOT r:PlannerMembershipEdge RETURN count(r) AS count"),
                ("PROFILE mixed label union and range filter", "MATCH (n) WHERE (n:PlannerLabelA OR n:PlannerLabelB) AND n.id > 0 RETURN count(n) AS count"),
                ("PROFILE optional bound expand with rows", "MATCH (a:PlannerPathPerson) WHERE a.name = 'a' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->(b) RETURN a.name, b.name"),
                ("PROFILE optional bound expand null extension", "MATCH (a:PlannerPathPerson) WHERE a.name = 'd' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->(b) RETURN a.name, b.name"),
                ("PROFILE optional expand grouped aggregation", "MATCH (s:PlannerMembershipStart) OPTIONAL MATCH (s)-[:PlannerMembershipEdge]->(t) RETURN s.name, count(t) AS targets ORDER BY s.name"),
                ("PROFILE optional hash join from bound terminal node", OPTIONAL_JOIN_TERMINAL_QUERY),
                ("PROFILE optional hash join from bound interior node", OPTIONAL_JOIN_INTERIOR_QUERY),
                ("PROFILE optional hash join with label-union scan", OPTIONAL_LABEL_UNION_JOIN_QUERY),
                ("PROFILE optional hash join with label-intersection scan", OPTIONAL_LABEL_INTERSECTION_JOIN_QUERY),
                ("PROFILE optional hash join with label-subtraction scan", OPTIONAL_LABEL_SUBTRACTION_JOIN_QUERY),
                ("PROFILE optional hash join with non-anchor label union", OPTIONAL_NON_ANCHOR_LABEL_UNION_JOIN_QUERY),
                ("PROFILE optional hash join with standalone negation", OPTIONAL_NEGATED_LABEL_JOIN_QUERY),
                ("PROFILE optional quantified hash join from bound start", OPTIONAL_QUANTIFIED_JOIN_START_QUERY),
                ("PROFILE optional quantified hash join from bound terminal", OPTIONAL_QUANTIFIED_JOIN_TERMINAL_QUERY),
                ("PROFILE optional quantified relationship with rows", "MATCH (a:PlannerPathPerson) WHERE a.name = 'a' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->{1,2}(b) RETURN size(r)"),
                ("PROFILE optional quantified relationship null extension", "MATCH (a:PlannerPathPerson) WHERE a.name = 'd' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->{1,2}(b) RETURN size(r)"),
            ]
            for name, query in profile_cases:
                neo_rows = query_rows(neo, args.neo4j_database, query)
                gql_rows = query_rows(gql, args.gql_database, query)
                if gql_rows != neo_rows:
                    print(f"FAIL {name} result rows: Neo4j={neo_rows!r} gql={gql_rows!r}")
                    failures += 1
                neo_metrics = profile_operator_metrics(neo, args.neo4j_database, query)
                gql_metrics = profile_operator_metrics(gql, args.gql_database, query)
                if gql_metrics != neo_metrics:
                    print(
                        f"FAIL {name}: Neo4j={neo_metrics!r} gql={gql_metrics!r}; "
                        f"Neo4j plan={query_operator_types(neo, args.neo4j_database, query)!r} "
                        f"gql plan={query_operator_types(gql, args.gql_database, query)!r}"
                    )
                    failures += 1
                else:
                    print(f"PASS {name}: {gql_metrics!r}")
            if failures:
                return 1
            print("PROFILE LABEL COUNTER PARITY: PASS")
            return 0
        # Index selectivity is sampled asynchronously after writes. Invalidate
        # outdated samples explicitly before comparing estimates; replanning
        # alone does not refresh index statistics.
        with neo.session(database=args.neo4j_database) as session:
            session.run("CALL db.resampleOutdatedIndexes()").consume()
        print("PASS Neo4j index statistics resampled before planner comparison")
        for name, query, operator_type, expected in cases:
            neo_rows = seek_estimate(neo, args.neo4j_database, query, operator_type)
            gql_rows = seek_estimate(gql, args.gql_database, query, operator_type)
            if math.isclose(neo_rows, expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, neo_rows, rel_tol=1e-9, abs_tol=1e-9):
                print(f"PASS {name}: estimatedRows={gql_rows:.12g}")
            else:
                print(
                    f"FAIL {name}: Neo4j={neo_rows:g} gql={gql_rows:g} "
                    f"expected={expected:g}"
                )
                failures += 1
        composite_range_cases = [
            (
                "composite node equality-prefix range with two bounds",
                "MATCH (n:PlannerCompositeRecord) "
                "WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 "
                "RETURN n.seq",
                "NodeIndexSeek",
            ),
            (
                "composite relationship equality-prefix range with two bounds",
                "MATCH ()-[r:PlannerCompositeEdge]->() "
                "WHERE r.tenant = 'wanted' AND r.score >= 40 AND r.score <= 60 "
                "RETURN r.seq",
                "RelationshipIndexSeek",
            ),
            (
                "composite node equality-prefix range with one bound",
                "MATCH (n:PlannerCompositeRecord) "
                "WHERE n.tenant = 'wanted' AND n.score >= 40 "
                "RETURN n.seq",
                "NodeIndexSeek",
            ),
            (
                "correlated skewed composite node range with two bounds",
                "MATCH (n:PlannerCompositeSkewRecord) "
                "WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 "
                "RETURN n.seq",
                "NodeIndexSeek",
            ),
            (
                "three-key composite node two equality prefixes and bounded range",
                "MATCH (n:PlannerCompositeThreeRecord) "
                "WHERE n.tenant = 'wanted' AND n.region = 0 "
                "AND n.score >= 40 AND n.score <= 60 RETURN n.seq",
                "NodeIndexSeek",
            ),
            (
                "three-key composite node correlated skew in equality-prefix and range keys",
                "MATCH (n:PlannerCompositeThreeSkewRecord) "
                "WHERE n.tenant = 'wanted' AND n.region = 0 "
                "AND n.score >= 40 AND n.score <= 60 RETURN n.seq",
                "NodeIndexSeek",
            ),
            (
                "composite relationship equality-prefix range with one bound",
                "MATCH ()-[r:PlannerCompositeEdge]->() "
                "WHERE r.tenant = 'wanted' AND r.score >= 40 "
                "RETURN r.seq",
                "RelationshipIndexSeek",
            ),
        ]
        for name, query, seek_type in composite_range_cases:
            neo_rows = query_rows(neo, args.neo4j_database, query)
            gql_rows = query_rows(gql, args.gql_database, query)
            neo_tree = query_operator_types(neo, args.neo4j_database, query)
            gql_tree = query_operator_types(gql, args.gql_database, query)
            neo_estimate = seek_estimate(neo, args.neo4j_database, query, seek_type)
            gql_estimate = seek_estimate(gql, args.gql_database, query, seek_type)
            if neo_rows != gql_rows or neo_tree != gql_tree:
                print(
                    f"FAIL {name}: rows/plan differ: Neo4j={neo_rows!r}/{neo_tree!r}; "
                    f"GrafQLite={gql_rows!r}/{gql_tree!r}"
                )
                failures += 1
            elif math.isclose(neo_estimate, gql_estimate, rel_tol=1e-9, abs_tol=1e-9):
                print(
                    f"PASS {name}: rows={len(gql_rows)}, estimatedRows={gql_estimate:.12g}, "
                    f"{' > '.join(gql_tree)}"
                )
            else:
                print(
                    f"FAIL {name}: rows={len(gql_rows)} and plan match "
                    f"({' > '.join(gql_tree)}), but sampled cost estimates differ: "
                    f"Neo4j={neo_estimate:g}, GrafQLite={gql_estimate:g}"
                )
                failures += 1
        for name, query in composite_prefix_cases:
            neo_rows = query_rows(neo, args.neo4j_database, query)
            gql_rows = query_rows(gql, args.gql_database, query)
            neo_tree = query_operator_types(neo, args.neo4j_database, query)
            gql_tree = query_operator_types(gql, args.gql_database, query)
            if neo_rows != gql_rows or neo_tree != gql_tree:
                print(
                    f"FAIL {name}: rows/plan differ: Neo4j={neo_rows!r}/{neo_tree!r}; "
                    f"GrafQLite={gql_rows!r}/{gql_tree!r}"
                )
                failures += 1
            else:
                print(f"PASS {name}: rows={len(gql_rows)}, {' > '.join(gql_tree)}")
        fixed_relationship_query = (
            "MATCH (a:PlannerPathPerson)-[:PlannerPathEdge]->(b) "
            "RETURN a.name, b.name"
        )
        neo_rows = query_estimate(neo, args.neo4j_database, fixed_relationship_query)
        gql_rows = query_estimate(gql, args.gql_database, fixed_relationship_query)
        neo_operators = query_operator_types(neo, args.neo4j_database, fixed_relationship_query)
        gql_operators = query_operator_types(gql, args.gql_database, fixed_relationship_query)
        if neo_rows == gql_rows == 4.0 and neo_operators == gql_operators:
            print(f"PASS fixed typed relationship root cardinality: {gql_rows:g}; {' > '.join(gql_operators)}")
        else:
            print(
                "FAIL fixed typed relationship root cardinality: "
                f"Neo4j={neo_rows:g} {neo_operators!r}; gql={gql_rows:g} {gql_operators!r}"
            )
            failures += 1
        independent_match_query = (
            "MATCH (a:PlannerLabelA) MATCH (b:PlannerLabelB) "
            "RETURN a, b"
        )
        neo_independent_operators = query_operator_types(
            neo, args.neo4j_database, independent_match_query
        )
        gql_independent_operators = query_operator_types(
            gql, args.gql_database, independent_match_query
        )
        neo_product_rows = operator_estimate(
            neo, args.neo4j_database, independent_match_query, "CartesianProduct"
        )
        gql_product_rows = operator_estimate(
            gql, args.gql_database, independent_match_query, "CartesianProduct"
        )
        if (
            neo_independent_operators == gql_independent_operators
            and math.isclose(neo_product_rows, gql_product_rows, rel_tol=1e-9, abs_tol=1e-5)
        ):
            print(
                "PASS independent sequential MATCH CartesianProduct: "
                f"estimatedRows={gql_product_rows:.12g}; {' > '.join(gql_independent_operators)}"
            )
        else:
            print(
                "FAIL independent sequential MATCH CartesianProduct: "
                f"Neo4j={neo_product_rows:g} {neo_independent_operators!r}; "
                f"gql={gql_product_rows:g} {gql_independent_operators!r}"
            )
            failures += 1
        independent_property_query = (
            "MATCH (a:PlannerLabelA) MATCH (b:PlannerLabelB) "
            "RETURN a.id, b.id"
        )
        neo_property_tree = explain_operator_tree(
            neo, args.neo4j_database, independent_property_query
        )
        gql_property_tree = explain_operator_tree(
            gql, args.gql_database, independent_property_query
        )
        if neo_property_tree == gql_property_tree:
            print(f"PASS independent scalar-property CacheProperties tree: {gql_property_tree!r}")
        else:
            print(
                "FAIL independent scalar-property CacheProperties tree: "
                f"Neo4j={neo_property_tree!r}; gql={gql_property_tree!r}"
            )
            failures += 1
        variable_path_cases = [
            (
                "quantified path with incompatible repetition boundary",
                "MATCH ((x:PlannerQPPBoundaryAnchor)-"
                "[:PlannerQPPBoundaryCommon]->(a:PlannerQPPBoundaryEnd)){1,2} "
                "RETURN 1 AS matched",
            ),
            (
                "multi-hop quantified path with incompatible repetition boundary",
                "MATCH ((a:PlannerQPPChainStart)-[:PlannerQPPChainR]->"
                "(b:PlannerQPPChainMiddle)-[:PlannerQPPChainS]->"
                "(c:PlannerQPPChainEnd)){1,2} RETURN 1 AS matched",
            ),
            (
                "variable relationship 1..2",
                "MATCH (a:PlannerPathPerson)-[:PlannerPathEdge*1..2]->(b) "
                "RETURN a.name, b.name",
            ),
            (
                "variable relationship fixed two hops",
                "MATCH (a:PlannerPathPerson)-[:PlannerPathEdge*2]->(b) "
                "RETURN a.name, b.name",
            ),
            (
                "quantified path one-hop segment, one-to-two repetitions",
                "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->"
                "(b:PlannerPathPerson)){1,2} RETURN 1 AS matched",
            ),
            (
                "quantified path two-hop segment, one-to-two repetitions",
                "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->"
                "(b:PlannerPathPerson)-[:PlannerPathEdge]->"
                "(c:PlannerPathPerson)){1,2} RETURN 1 AS matched",
            ),
            ("quantified path four-segment mixed-type, one-to-two repetitions", FOUR_SEGMENT_QPP_QUERY),
            ("quantified path five-segment mixed-type, one-to-two repetitions", FIVE_SEGMENT_QPP_QUERY),
            ("quantified path six-segment mixed-type, one-to-two repetitions", SIX_SEGMENT_QPP_QUERY),
            ("quantified path seven-segment mixed-type, one-to-two repetitions", SEVEN_SEGMENT_QPP_QUERY),
            ("quantified path eight-segment mixed-type, one-to-two repetitions", EIGHT_SEGMENT_QPP_QUERY),
            ("quantified path nine-segment mixed-type, one-to-two repetitions", NINE_SEGMENT_QPP_QUERY),
            ("quantified path ten-segment mixed-type, one-to-two repetitions", TEN_SEGMENT_QPP_QUERY),
        ]
        for name, query in variable_path_cases:
            neo_result_rows = query_rows(neo, args.neo4j_database, query)
            gql_result_rows = query_rows(gql, args.gql_database, query)
            if name == "quantified path ten-segment mixed-type, one-to-two repetitions":
                one_repetition = (1,) * 10
                two_repetitions = (2,) * 10
                expected_group_sizes = sorted(
                    [one_repetition, one_repetition, two_repetitions], key=repr
                )
                if neo_result_rows != expected_group_sizes or gql_result_rows != expected_group_sizes:
                    print(
                        "FAIL ten-segment relationship group variables: "
                        f"expected={expected_group_sizes!r}; Neo4j={neo_result_rows!r}; "
                        f"GrafQLite={gql_result_rows!r}"
                    )
                    failures += 1
            neo_rows = query_estimate(neo, args.neo4j_database, query)
            gql_rows = query_estimate(gql, args.gql_database, query)
            neo_operators = query_operator_types(neo, args.neo4j_database, query)
            gql_operators = query_operator_types(gql, args.gql_database, query)
            # Node-count statistics and their sampling differ slightly between
            # engines; verify the relationship fan-out model within 1e-5 rows.
            estimate_tolerance = 0.025 if "incompatible repetition boundary" in name else 1e-9
            estimates_match = math.isclose(
                neo_rows, gql_rows, rel_tol=estimate_tolerance, abs_tol=1e-5
            )
            if neo_result_rows == gql_result_rows and estimates_match and neo_operators == gql_operators:
                print(
                    f"PASS {name}: resultRows={len(gql_result_rows)}, "
                    f"estimatedRows Neo4j={neo_rows:.12g} gql={gql_rows:.12g}"
                )
            else:
                print(
                    f"FAIL {name}: resultRows Neo4j={neo_result_rows!r} gql={gql_result_rows!r}; "
                    f"estimates/plans Neo4j={neo_rows:g} {neo_operators!r}; "
                    f"gql={gql_rows:g} {gql_operators!r}; "
                    f"Neo4j estimates={explain_estimate_tree(neo, args.neo4j_database, query)!r}; "
                    f"gql estimates={explain_estimate_tree(gql, args.gql_database, query)!r}"
                )
                failures += 1
        neo_deep_tree = query_operator_types(neo, args.neo4j_database, FOUR_SEGMENT_QPP_QUERY)
        gql_deep_tree = query_operator_types(gql, args.gql_database, FOUR_SEGMENT_QPP_QUERY)
        if neo_deep_tree == gql_deep_tree:
            print(f"PASS four-segment QPP EXPLAIN operator tree: {' > '.join(gql_deep_tree)}")
        else:
            print(f"FAIL four-segment QPP EXPLAIN tree: Neo4j={neo_deep_tree!r}; gql={gql_deep_tree!r}")
            failures += 1
            neo_profile = profile_expansion_metrics(neo, args.neo4j_database, query)
            gql_profile = profile_expansion_metrics(gql, args.gql_database, query)
            if neo_profile and neo_profile == gql_profile:
                print(f"PASS {name} PROFILE actual rows: {gql_profile!r}")
            else:
                print(f"FAIL {name} PROFILE actual rows: Neo4j={neo_profile!r}; gql={gql_profile!r}")
                failures += 1
        correlated_path_query = (
            "MATCH (a:PlannerCorrelatedStart) "
            "MATCH (a)-[r:PlannerCorrelatedEdge*1..2]->(b:PlannerCorrelatedEnd) "
            "RETURN a, b"
        )
        neo_correlated_operators = query_operator_types(
            neo, args.neo4j_database, correlated_path_query
        )
        gql_correlated_operators = query_operator_types(
            gql, args.gql_database, correlated_path_query
        )
        expected_correlated_operators = [
            "ProduceResults", "Filter", "VarLengthExpand(All)", "NodeByLabelScan"
        ]
        if neo_correlated_operators == gql_correlated_operators == expected_correlated_operators:
            print(
                "PASS correlated variable-path operator tree: "
                + " > ".join(gql_correlated_operators)
            )
        else:
            print(
                "FAIL correlated variable-path operator tree: "
                f"Neo4j={neo_correlated_operators!r}; gql={gql_correlated_operators!r}"
            )
            failures += 1
        neo_correlated_rows = query_estimate(
            neo, args.neo4j_database, correlated_path_query
        )
        gql_correlated_rows = query_estimate(
            gql, args.gql_database, correlated_path_query
        )
        if math.isclose(neo_correlated_rows, gql_correlated_rows, rel_tol=1e-9, abs_tol=1e-5):
            print(
                "PASS correlated variable-path estimatedRows: "
                f"Neo4j={neo_correlated_rows:.12g}; gql={gql_correlated_rows:.12g}"
            )
        else:
            print(
                "FAIL correlated variable-path estimatedRows: "
                f"Neo4j={neo_correlated_rows:.12g}; gql={gql_correlated_rows:.12g}"
            )
            failures += 1
        correlated_qpp_query = (
            "MATCH (anchor:PlannerPathAnchor) "
            "MATCH ((x:PlannerPathPerson)-[:PlannerPathEdge]->"
            "(y:PlannerPathPerson)){1,2} WHERE x[0] = anchor "
            "RETURN anchor.name, y[-1].name"
        )
        neo_qpp_rows = query_rows(neo, args.neo4j_database, correlated_qpp_query)
        gql_qpp_rows = query_rows(gql, args.gql_database, correlated_qpp_query)
        if neo_qpp_rows == gql_qpp_rows:
            print(f"PASS correlated QPP result rows: {gql_qpp_rows!r}")
        else:
            print(f"FAIL correlated QPP result rows: Neo4j={neo_qpp_rows!r}; gql={gql_qpp_rows!r}")
            failures += 1
        neo_qpp_tree = query_operator_types(neo, args.neo4j_database, correlated_qpp_query)
        gql_qpp_tree = query_operator_types(gql, args.gql_database, correlated_qpp_query)
        if neo_qpp_tree == gql_qpp_tree:
            print(f"PASS correlated QPP operator tree: {' > '.join(gql_qpp_tree)}")
        else:
            print(
                "FAIL correlated QPP operator tree: "
                f"Neo4j={' > '.join(neo_qpp_tree)}; "
                f"GrafQLite={' > '.join(gql_qpp_tree)}"
            )
            failures += 1
        neo_qpp_estimate = query_estimate(neo, args.neo4j_database, correlated_qpp_query)
        gql_qpp_estimate = query_estimate(gql, args.gql_database, correlated_qpp_query)
        if math.isclose(neo_qpp_estimate, gql_qpp_estimate, rel_tol=1e-9, abs_tol=1e-5):
            print(f"PASS correlated QPP estimatedRows: {gql_qpp_estimate:.12g}")
        else:
            neo_qpp_estimate_tree = explain_estimate_tree(
                neo, args.neo4j_database, correlated_qpp_query
            )
            gql_qpp_estimate_tree = explain_estimate_tree(
                gql, args.gql_database, correlated_qpp_query
            )
            print(
                "FAIL correlated QPP estimatedRows: "
                f"Neo4j={neo_qpp_estimate:.12g}; GrafQLite={gql_qpp_estimate:.12g}; "
                f"Neo4j tree={neo_qpp_estimate_tree!r}; "
                f"GrafQLite tree={gql_qpp_estimate_tree!r}"
            )
            failures += 1
        neo_qpp_profile = profile_expansion_metrics(neo, args.neo4j_database, correlated_qpp_query)
        gql_qpp_profile = profile_expansion_metrics(gql, args.gql_database, correlated_qpp_query)
        if neo_qpp_profile and neo_qpp_profile == gql_qpp_profile:
            print(f"PASS correlated QPP PROFILE rows/dbHits: {gql_qpp_profile!r}")
        else:
            print(f"FAIL correlated QPP PROFILE rows/dbHits: Neo4j={neo_qpp_profile!r}; gql={gql_qpp_profile!r}")
            failures += 1
        neo_population, neo_a, neo_b, neo_intersection, neo_union = label_statistics(
            neo, args.neo4j_database
        )
        gql_population, gql_a, gql_b, gql_intersection, gql_union = label_statistics(
            gql, args.gql_database
        )
        expected_by_case = {
            1: (neo_intersection, gql_intersection),
            2: (neo_union, gql_union),
            3: (neo_a, gql_a),
        }
        for name, query, estimate_kind in label_cases:
            neo_result_rows = query_rows(neo, args.neo4j_database, query)
            gql_result_rows = query_rows(gql, args.gql_database, query)
            if neo_result_rows == gql_result_rows:
                print(f"PASS {name} result rows: {len(gql_result_rows)}")
            else:
                print(
                    f"FAIL {name} result rows: Neo4j={neo_result_rows!r}; "
                    f"gql={gql_result_rows!r}"
                )
                failures += 1
            neo_rows = query_estimate(neo, args.neo4j_database, query)
            gql_rows = query_estimate(gql, args.gql_database, query)
            neo_expected, gql_expected = expected_by_case[estimate_kind]
            if math.isclose(neo_rows, neo_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, gql_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, neo_rows, rel_tol=1e-9, abs_tol=1e-9):
                print(f"PASS {name}: estimatedRows={gql_rows:.12g}")
            else:
                print(
                    f"FAIL {name}: Neo4j={neo_rows:g} gql={gql_rows:g} "
                    f"expected Neo4j/GrafQLite={neo_expected:g}/{gql_expected:g} "
                    f"(node populations {neo_population:g}/{gql_population:g})"
                )
                failures += 1
            if estimate_kind == 3 or name.startswith(("nested ", "repeated ")):
                neo_operators = query_operator_types(neo, args.neo4j_database, query)
                gql_operators = query_operator_types(gql, args.gql_database, query)
                if neo_operators == gql_operators:
                    print(f"PASS {name} operator tree: {' > '.join(gql_operators)}")
                else:
                    print(f"FAIL {name} operator tree: Neo4j={neo_operators!r}; gql={gql_operators!r}")
                    failures += 1
        for name, query, selectivity in label_expression_filter_cases:
            neo_rows = query_estimate(neo, args.neo4j_database, query)
            gql_rows = query_estimate(gql, args.gql_database, query)
            neo_expected = neo_union * selectivity
            gql_expected = gql_union * selectivity
            if math.isclose(neo_rows, neo_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, gql_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, neo_rows, rel_tol=1e-9, abs_tol=1e-9):
                print(f"PASS {name}: estimatedRows={gql_rows:.12g}")
            else:
                print(
                    f"FAIL {name}: Neo4j={neo_rows:g} gql={gql_rows:g} "
                    f"expected Neo4j/GrafQLite={neo_expected:g}/{gql_expected:g}"
                )
                failures += 1
            neo_operators = query_operator_types(neo, args.neo4j_database, query)
            gql_operators = query_operator_types(gql, args.gql_database, query)
            if neo_operators != gql_operators:
                print(f"FAIL {name} operator tree: Neo4j={neo_operators!r}; gql={gql_operators!r}")
                failures += 1
            else:
                print(f"PASS {name} operator tree: {' > '.join(gql_operators)}")
        filter_expected = {
            "a": (neo_a, gql_a),
            "not_a": (neo_population - neo_a, gql_population - gql_a),
            "intersection": (neo_intersection, gql_intersection),
            "union": (neo_union, gql_union),
            "mixed_a": (neo_a * 0.3, gql_a * 0.3),
            "mixed_not_a": ((neo_population - neo_a) * 0.3, (gql_population - gql_a) * 0.3),
            "mixed_not_a_b": (
                neo_b * (neo_population - neo_a) / neo_population * 0.3,
                gql_b * (gql_population - gql_a) / gql_population * 0.3,
            ),
            "or_a_range": (
                neo_a + neo_population * 0.3 - neo_a * 0.3,
                gql_a + gql_population * 0.3 - gql_a * 0.3,
            ),
            "or_not_a_range": (
                (neo_population - neo_a) + neo_population * 0.3 - (neo_population - neo_a) * 0.3,
                (gql_population - gql_a) + gql_population * 0.3 - (gql_population - gql_a) * 0.3,
            ),
            "or_a_b_range": (
                neo_union + neo_population * 0.3 - neo_union * 0.3,
                gql_union + gql_population * 0.3 - gql_union * 0.3,
            ),
            "or_a_equality": (
                neo_a + neo_population * 0.05 - neo_a * 0.05,
                gql_a + gql_population * 0.05 - gql_a * 0.05,
            ),
            "and_union_range": (neo_union * 0.3, gql_union * 0.3),
        }
        for name, query, estimate_kind in label_filter_cases:
            neo_rows = query_estimate(neo, args.neo4j_database, query)
            gql_rows = query_estimate(gql, args.gql_database, query)
            neo_expected, gql_expected = filter_expected[estimate_kind]
            if math.isclose(neo_rows, neo_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, gql_expected, rel_tol=1e-9, abs_tol=1e-9) and math.isclose(gql_rows, neo_rows, rel_tol=1e-9, abs_tol=1e-9):
                print(f"PASS {name}: estimatedRows={gql_rows:.12g}")
            else:
                print(
                    f"FAIL {name}: Neo4j={neo_rows:g} gql={gql_rows:g} "
                    f"expected Neo4j/GrafQLite={neo_expected:g}/{gql_expected:g} "
                    f"(node populations {neo_population:g}/{gql_population:g})"
                )
                failures += 1
            if estimate_kind in {"a", "intersection", "union", "mixed_a", "mixed_not_a", "mixed_not_a_b", "or_a_range", "or_not_a_range", "or_a_b_range", "or_a_equality", "and_union_range"}:
                neo_operators = query_operator_types(neo, args.neo4j_database, query)
                gql_operators = query_operator_types(gql, args.gql_database, query)
                if neo_operators != gql_operators:
                    print(f"FAIL {name} operator tree: Neo4j={neo_operators!r} gql={gql_operators!r}")
                    failures += 1
                else:
                    print(f"PASS {name} operator tree: {' > '.join(gql_operators)}")
        for name, query in relationship_type_cases:
            neo_rows = query_estimate(neo, args.neo4j_database, query)
            gql_rows = query_estimate(gql, args.gql_database, query)
            neo_operators = query_operator_types(neo, args.neo4j_database, query)
            gql_operators = query_operator_types(gql, args.gql_database, query)
            if math.isclose(neo_rows, gql_rows, rel_tol=1e-9, abs_tol=1e-9) and neo_operators == gql_operators:
                print(f"PASS {name}: estimatedRows={gql_rows:.12g}; {' > '.join(gql_operators)}")
            else:
                print(f"FAIL {name}: Neo4j={neo_rows:g} {neo_operators!r}; gql={gql_rows:g} {gql_operators!r}")
                failures += 1
        profile_cases = [
            ("PROFILE label scan/projection", "MATCH (n:PlannerLabelA) RETURN n.id"),
            ("PROFILE two-label pattern scan/filter", "MATCH (n:PlannerLabelA:PlannerLabelB) RETURN n.id"),
            ("PROFILE optional expand grouped aggregation", "MATCH (s:PlannerMembershipStart) OPTIONAL MATCH (s)-[:PlannerMembershipEdge]->(t) RETURN s.name, count(t) AS targets ORDER BY s.name"),
            ("PROFILE ordered range seek with LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id ORDER BY n.id DESC LIMIT 5"),
            ("PROFILE ordered range WITH LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 WITH n.id AS id ORDER BY id DESC LIMIT 5 RETURN id"),
            ("PROFILE ordered range seek without LIMIT", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id ORDER BY n.id DESC"),
            ("PROFILE asin ordered by unit-interval range index", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -1 AND n.value <= 1 RETURN asin(n.value) AS value ORDER BY value"),
            ("PROFILE acos reverse-ordered by unit-interval range index", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -1 AND n.value <= 1 RETURN acos(n.value) AS value ORDER BY value DESC"),
            ("PROFILE asin order outside proven domain", "MATCH (n:PlannerUnitInterval) WHERE n.value >= -2 AND n.value <= 2 RETURN asin(n.value) AS value ORDER BY value"),
            ("PROFILE range seek without ORDER", "MATCH (n:PlannerMembershipPerson) WHERE n.id >= 990 RETURN n.id"),
            ("PROFILE range-ordered aggregation", "MATCH (n:PlannerMembershipPerson) WHERE n.grp >= 0 RETURN n.grp AS grp, count(*) AS total ORDER BY grp"),
            ("PROFILE range-ordered DISTINCT", "MATCH (n:PlannerMembershipPerson) WHERE n.grp >= 0 RETURN DISTINCT n.grp AS grp ORDER BY grp"),
            ("PROFILE range-ordered WITH aggregation", "MATCH (n:PlannerMembershipPerson) WHERE n.grp >= 0 WITH n.grp AS grp, count(*) AS total RETURN grp, total ORDER BY grp"),
            ("PROFILE range-ordered WITH DISTINCT", "MATCH (n:PlannerMembershipPerson) WHERE n.grp >= 0 WITH DISTINCT n.grp AS grp RETURN grp ORDER BY grp"),
            ("PROFILE computed composite multi-key aggregation through WITH", "MATCH (n:PlannerCompositeRecord {score: 98}) WHERE n.seq >= 0 WITH n.score + 1 AS score, n.seq + 10 AS seq, count(*) AS total RETURN score, seq, total ORDER BY score, seq"),
            ("PROFILE relationship range seek", "MATCH ()-[r:PlannerMembershipEdge]->() WHERE r.score >= 36 RETURN r.score"),
            ("PROFILE composite node range seek with two bounds", "MATCH (n:PlannerCompositeRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 RETURN n.seq"),
            ("PROFILE correlated skewed composite node range", "MATCH (n:PlannerCompositeSkewRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 AND n.score <= 60 RETURN n.seq"),
            ("PROFILE composite relationship range seek with two bounds", "MATCH ()-[r:PlannerCompositeEdge]->() WHERE r.tenant = 'wanted' AND r.score >= 40 AND r.score <= 60 RETURN r.seq"),
            ("PROFILE composite node range seek with one bound", "MATCH (n:PlannerCompositeRecord) WHERE n.tenant = 'wanted' AND n.score >= 40 RETURN n.seq"),
            ("PROFILE composite relationship range seek with one bound", "MATCH ()-[r:PlannerCompositeEdge]->() WHERE r.tenant = 'wanted' AND r.score >= 40 RETURN r.seq"),
            ("PROFILE constant projection", "MATCH (n:PlannerPathPerson) RETURN 1 AS matched"),
            ("PROFILE fixed relationship expansion", "MATCH (a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson) RETURN 1 AS matched"),
            ("PROFILE selective fixed Expand(All)", "MATCH (a:PlannerPathAnchor)-[:PlannerPathEdge]->(b:PlannerPathPerson) RETURN 1 AS matched"),
            ("PROFILE one-hop quantified path branch", "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson)){1,2} RETURN 1 AS matched"),
            ("PROFILE two-hop quantified path branches", "MATCH ((a:PlannerPathPerson)-[:PlannerPathEdge]->(b:PlannerPathPerson)-[:PlannerPathEdge]->(c:PlannerPathPerson)){1,2} RETURN 1 AS matched"),
            ("PROFILE mixed-type quantified path branches", "MATCH ((a:PlannerMixedPathPerson)-[:PlannerMixedPathR]->(b:PlannerMixedPathPerson)-[:PlannerMixedPathS]->(c:PlannerMixedPathPerson)){1,2} RETURN 1 AS matched"),
            ("PROFILE three-segment mixed-type quantified path", "MATCH ((a:PlannerThreeSegmentPerson)-[:PlannerThreeR]->(b:PlannerThreeSegmentPerson)-[:PlannerThreeS]->(c:PlannerThreeSegmentPerson)-[:PlannerThreeT]->(d:PlannerThreeSegmentPerson)){1,2} RETURN 1 AS matched"),
            ("PROFILE four-segment mixed-type quantified path", FOUR_SEGMENT_QPP_QUERY),
            ("PROFILE six-segment mixed-type quantified path", SIX_SEGMENT_QPP_QUERY),
            ("PROFILE seven-segment mixed-type quantified path", SEVEN_SEGMENT_QPP_QUERY),
            ("PROFILE eight-segment mixed-type quantified path", EIGHT_SEGMENT_QPP_QUERY),
            ("PROFILE nine-segment mixed-type quantified path", NINE_SEGMENT_QPP_QUERY),
            ("PROFILE ten-segment mixed-type quantified path", TEN_SEGMENT_QPP_QUERY),
            ("PROFILE independent scalar properties", "MATCH (a:PlannerLabelA) MATCH (b:PlannerLabelB) RETURN a.id, b.id"),
            ("PROFILE label scan/filter/property reuse", "MATCH (n) WHERE n:PlannerLabelA AND n.id > 0 RETURN n.id"),
            ("PROFILE label intersection", "MATCH (n) WHERE n:PlannerLabelA AND n:PlannerLabelB RETURN count(n) AS count"),
            ("PROFILE label union", "MATCH (n) WHERE n:PlannerLabelA OR n:PlannerLabelB RETURN count(n) AS count"),
            ("PROFILE label-expression intersection scan", "MATCH (n:PlannerLabelA&PlannerLabelB) RETURN n.id"),
            ("PROFILE label-expression union scan", "MATCH (n:PlannerLabelA|PlannerLabelB) RETURN n.id"),
            ("PROFILE label-expression union property-map filter", "MATCH (n:PlannerLabelA|PlannerLabelB {id: 42}) RETURN n.id"),
            ("PROFILE label-expression union inline filter", "MATCH (n:PlannerLabelA|PlannerLabelB WHERE n.id = 42) RETURN n.id"),
            ("PROFILE label subtraction", "MATCH (n) WHERE NOT n:PlannerLabelA AND n:PlannerLabelB AND n.id > 0 RETURN count(n) AS count"),
            ("PROFILE relationship type scan", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge RETURN count(r) AS count"),
            ("PROFILE relationship type union scan", "MATCH ()-[r]-() WHERE r:PlannerMembershipEdge OR r:PlannerMembershipOther RETURN count(r) AS count"),
            ("PROFILE relationship type filter", "MATCH ()-[r]-() WHERE NOT r:PlannerMembershipEdge RETURN count(r) AS count"),
            ("PROFILE mixed label union and range filter", "MATCH (n) WHERE (n:PlannerLabelA OR n:PlannerLabelB) AND n.id > 0 RETURN count(n) AS count"),
            ("PROFILE optional quantified relationship with rows", "MATCH (a:PlannerPathPerson) WHERE a.name = 'a' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->{1,2}(b) RETURN size(r)"),
            ("PROFILE optional quantified relationship null extension", "MATCH (a:PlannerPathPerson) WHERE a.name = 'd' OPTIONAL MATCH (a)-[r:PlannerPathEdge]->{1,2}(b) RETURN size(r)"),
            ("PROFILE optional quantified hash join from bound start", OPTIONAL_QUANTIFIED_JOIN_START_QUERY),
            ("PROFILE optional quantified hash join from bound terminal", OPTIONAL_QUANTIFIED_JOIN_TERMINAL_QUERY),
        ]
        for name, query in profile_cases:
            neo_rows = query_rows(neo, args.neo4j_database, query)
            gql_rows = query_rows(gql, args.gql_database, query)
            if neo_rows != gql_rows:
                print(f"FAIL {name} result rows: Neo4j={neo_rows!r} gql={gql_rows!r}")
                failures += 1
            neo_metrics = profile_operator_metrics(neo, args.neo4j_database, query)
            gql_metrics = profile_operator_metrics(gql, args.gql_database, query)
            if gql_metrics != neo_metrics:
                print(f"FAIL {name}: Neo4j={neo_metrics!r} gql={gql_metrics!r}")
                failures += 1
            else:
                print(f"PASS {name}: {gql_metrics!r}")
        computed_profile_cases = [
            ("PROFILE composite range-ordered multi-key aggregation", "MATCH (n:PlannerCompositeRecord {score: 98}) WHERE n.seq >= 0 RETURN n.score AS score, n.seq AS seq, count(*) AS total ORDER BY score, seq"),
            ("PROFILE composite range-ordered multi-key DISTINCT through WITH", "MATCH (n:PlannerCompositeRecord {score: 98}) WHERE n.seq >= 0 WITH DISTINCT n.score AS score, n.seq AS seq RETURN score, seq ORDER BY score, seq"),
        ]
        for name, query in computed_profile_cases:
            neo_rows = query_rows(neo, args.neo4j_database, query)
            gql_rows = query_rows(gql, args.gql_database, query)
            if neo_rows != gql_rows:
                print(f"FAIL {name} result rows: Neo4j={neo_rows!r} gql={gql_rows!r}")
                failures += 1
                continue
            neo_metrics = profile_operator_metrics(neo, args.neo4j_database, query)
            gql_metrics = profile_operator_metrics(gql, args.gql_database, query)
            if gql_metrics == neo_metrics:
                print(f"PASS {name}: rows, operator sequence, and PROFILE counters match: {gql_metrics!r}")
            else:
                print(f"FAIL {name}: rows match but PROFILE counters differ: Neo4j={neo_metrics!r} gql={gql_metrics!r}")
                failures += 1
        if failures:
            return 1
        print("PLANNER CARDINALITY PARITY: PASS")
        return 0
    finally:
        # Later checks need a database without other nodes, which would change
        # the planner's estimates.
        clear_fixture(neo, args.neo4j_database)
        clear_fixture(gql, args.gql_database)
        neo.close()
        gql.close()


if __name__ == "__main__":
    sys.exit(main())
