import json, sys
sys.path.insert(0, "/engine")
import clickhouse as c


def many(sql):
    for stmt in sql.split(";;"):
        if stmt.strip():
            c.query(stmt)


if sys.argv[1] == "seed":
    many("""
CREATE TABLE kuso.big (id UInt64, s String CODEC(NONE)) ENGINE=MergeTree ORDER BY id;;
INSERT INTO kuso.big SELECT number, randomPrintableASCII(200) FROM numbers(300000);;
CREATE TABLE kuso.agg (d Date, u AggregateFunction(uniq, UInt64)) ENGINE=AggregatingMergeTree ORDER BY d;;
CREATE MATERIALIZED VIEW kuso.to_agg TO kuso.agg AS SELECT toDate('2026-01-01') AS d, uniqState(id) AS u FROM kuso.big GROUP BY d;;
CREATE MATERIALIZED VIEW kuso.own_storage ENGINE=SummingMergeTree ORDER BY k AS SELECT id%10 AS k, count() AS c FROM kuso.big GROUP BY k;;
INSERT INTO kuso.big SELECT number+1000000, 'x' FROM numbers(100);;
CREATE DATABASE `odd db.ж`;;
CREATE TABLE `odd db.ж`.`t.1 \\`x` (a Int32) ENGINE=Log;;
INSERT INTO `odd db.ж`.`t.1 \\`x` VALUES (7);;
CREATE TABLE kuso.small (id UInt64, s String) ENGINE=MergeTree ORDER BY id;;
INSERT INTO kuso.small VALUES (1, 'one');;
CREATE DICTIONARY kuso.dict (id UInt64, s String) PRIMARY KEY id SOURCE(CLICKHOUSE(TABLE 'small' DB 'kuso' USER 'default' PASSWORD 'pw')) LAYOUT(FLAT()) LIFETIME(0);;
CREATE FUNCTION addone AS (x) -> x+1;;
CREATE ROLE reader;;
GRANT SELECT ON kuso.* TO reader;;
CREATE USER bob IDENTIFIED WITH sha256_password BY 'bobpw' DEFAULT ROLE reader;;
GRANT reader TO bob""")
elif sys.argv[1] == "damage":
    many("""
DROP DATABASE `odd db.ж` SYNC;;
DROP TABLE kuso.agg SYNC;;
ALTER TABLE kuso.big DELETE WHERE id % 2 = 0 SETTINGS mutations_sync=1;;
INSERT INTO kuso.small VALUES (2, 'made after the backup');;
DROP FUNCTION addone;;
DROP USER bob;;
DROP ROLE reader;;
CREATE TABLE kuso.newer (a Int32) ENGINE=MergeTree ORDER BY a""")
elif sys.argv[1] == "newer":
    print(c.query("SELECT name FROM system.tables WHERE database = 'kuso' AND name = 'newer'").strip())
elif sys.argv[1] == "show":
    db = sys.argv[3] if len(sys.argv) > 3 else "kuso"
    print(json.dumps([c.query(q.replace("kuso.", db + ".")).strip() for q in (
        "SELECT count(), sum(cityHash64(*)) FROM kuso.big",
        "SELECT uniqMerge(u) FROM kuso.agg",
        "SELECT sum(c) FROM kuso.own_storage",
        "SELECT a FROM `odd db.ж`.`t.1 \\`x`",
        "SELECT * FROM kuso.small",
    )] + ([] if db != "kuso" else [c.query(q).strip() for q in (
        "SELECT dictGet('kuso.dict', 's', toUInt64(1))",
        "SELECT addone(4)",
        "SHOW GRANTS FOR bob",
        "SELECT name FROM system.tables WHERE database = 'kuso' AND name NOT LIKE '.inner%' AND name <> 'newer' ORDER BY name",
    )])))
