# Rewrites a mysqldump so tables with generated columns load. The MariaDB
# client dumps their values, MySQL refuses them (error 3105), and by then the
# table was already dropped. The rows of such a table go into a temporary
# table of plain columns and are copied over without the generated ones.
# Routine, trigger and event bodies are code, not dump statements.
/^DELIMITER / { raw = ($2 != ";"); print; next }
raw { print; next }
/^CREATE TABLE `/ {
  t = $0; sub(/^CREATE TABLE /, "", t); sub(/ \($/, "", t)
  create = 1; gen = 0; all = ""; plain = ""
  print; next
}
create && match($0, /^  `([^`]|``)+`/) {
  col = substr($0, 3, RLENGTH - 2); rest = substr($0, RLENGTH + 1)
  # Defaults, comments and enum values may say anything.
  gsub(/'([^']|'')*'/, "", rest)
  all = all (all == "" ? "" : ",") col
  if (rest ~ / GENERATED ALWAYS AS \(/) gen = 1
  else plain = plain (plain == "" ? "" : ",") col
  print; next
}
create && /^\)/ {
  create = 0
  if (gen && plain != "") { plainOf[t] = plain; allOf[t] = all }
  print; next
}
/^INSERT INTO `/ && match($0, /^INSERT INTO `([^`]|``)+`/) {
  t = substr($0, 13, RLENGTH - 12)
  if (t in plainOf) {
    if (loading != t) print "CREATE TEMPORARY TABLE `_kuso_load` AS SELECT " allOf[t] " FROM " t " LIMIT 0;"
    loading = t
    print "INSERT INTO `_kuso_load`" substr($0, RLENGTH + 1)
    next
  }
}
loading != "" && (/^UNLOCK TABLES;$/ || /^\/\*!40000 ALTER TABLE .* ENABLE KEYS \*\/;$/) {
  print "INSERT INTO " loading " (" plainOf[loading] ") SELECT " plainOf[loading] " FROM `_kuso_load`;"
  print "DROP TEMPORARY TABLE `_kuso_load`;"
  loading = ""
}
{ print }
