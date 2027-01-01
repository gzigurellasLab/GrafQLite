CREATE (:Value {k: 'null text', v: ''}), (:Value {k: 'text', v: 'Grüße 😀 \'"\\ end'}), (:Value {k: 'true', v: true}), (:Value {k: 'integer', v: -9223372036854775808}), (:Value {k: 'float', v: 0.1}), (:Value {k: 'NaN', v: 0.0/0.0}), (:Value {k: 'infinity', v: -1.0/0.0})
CREATE (:Value {k: 'date', v: date('2024-02-29')}), (:Value {k: 'local time', v: localtime('23:59:59.123456789')}), (:Value {k: 'time', v: time('12:00:00+05:30')}), (:Value {k: 'local datetime', v: localdatetime('1900-01-01T00:00:00')}), (:Value {k: 'datetime with offset', v: datetime('2024-01-01T00:00:00-08:00')}), (:Value {k: 'datetime with zone', v: datetime('2024-07-01T00:00:00[Europe/Rome]')}), (:Value {k: 'duration', v: duration('P1Y2M3DT4H5M6.789S')})
CREATE (:Value {k: 'point 2d', v: point({x: 1.5, y: -2})}), (:Value {k: 'wgs-84', v: point({longitude: 12.5, latitude: 41.9})})
CREATE (:Value {k: 'integers', v: [1, 2, 3]}), (:Value {k: 'texts', v: ['a', '']}), (:Value {k: 'empty', v: []}), (:Value {k: 'dates', v: [date('2024-01-01')]}), (:Value {k: 'floats', v: [1.0, 2.5]}), (:Value {k: 'booleans', v: [true, false]}), (:Value {k: 'points', v: [point({x: 1, y: 2})]})
CYPHER 25 CREATE (:Value {k: 'vector', v: vector([1, 2, 3], 3, FLOAT32)}), (:Value {k: 'vector of integers', v: vector([1, -2], 2, INTEGER8)})
CREATE (:Person:Admin {name: 'Ada', age: 36, bio: 'mathematics and engines'})-[:KNOWS {since: 1833, note: 'letters'}]->(:Person {name: 'Charles', age: 44, bio: 'difference engines'}), (:Person {name: 'Mary', age: 50, bio: 'astronomy'}), (:`Odd label` {`odd key`: 1})
MATCH (a {name: 'Ada'}), (m {name: 'Mary'}) CREATE (m)-[:TEACHES]->(a), (a)-[:SELF]->(a)
CREATE (:Doc {title: 'one', e: [1.0, 0.0, 0.0]}), (:Doc {title: 'two', e: [0.0, 1.0, 0.0]})
CREATE INDEX person_age FOR (n:Person) ON (n.age)
CREATE INDEX person_two FOR (n:Person) ON (n.name, n.age)
CREATE TEXT INDEX person_bio FOR (n:Person) ON (n.bio)
CREATE POINT INDEX value_point FOR (n:Value) ON (n.v)
CREATE INDEX knows_since FOR ()-[r:KNOWS]-() ON (r.since)
CREATE FULLTEXT INDEX bios FOR (n:Person) ON EACH [n.bio]
CREATE VECTOR INDEX docs FOR (n:Doc) ON (n.e) OPTIONS {indexConfig: {`vector.dimensions`: 3, `vector.similarity_function`: 'cosine'}}
CREATE CONSTRAINT person_name FOR (n:Person) REQUIRE n.name IS UNIQUE
CREATE CONSTRAINT doc_title FOR (n:Doc) REQUIRE n.title IS NOT NULL
CREATE CONSTRAINT doc_type FOR (n:Doc) REQUIRE n.title IS :: STRING
CREATE CONSTRAINT person_key FOR (n:Admin) REQUIRE (n.name, n.age) IS NODE KEY
CREATE (:Gone {x: 1})
MATCH (n:Gone) DELETE n
