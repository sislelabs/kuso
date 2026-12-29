package backup

import _ "embed"

// The kinds whose backup and restore are a script of their own. The chart
// runs the same file in its backup CronJob: operator/helm-charts/kusoaddon/
// files/<kind>.py must be identical (TestEngineScriptsMatchTheChart).
var (
	//go:embed scripts/clickhouse.py
	clickhousePy string
	//go:embed scripts/nats.py
	natsPy string
	//go:embed scripts/meilisearch.py
	meilisearchPy string
	//go:embed scripts/rabbitmq.py
	rabbitmqPy string
	//go:embed scripts/redpanda.py
	redpandaPy string
)

// engineProducer restores a kind with its script. Payload, ext and port are
// what the chart's backup-cronjob-engines.yaml writes and waits for.
type engineProducer struct {
	kind, payload, ext, port string
	script                   *string
	// packed: the artifact is what the script reads, not an archive of it.
	packed bool
}

// engineProducers are registered in NewDefaultRegistry.
var engineProducers = []engineProducer{
	{kind: "clickhouse", payload: "clickhouse_backup", ext: "tar.gz", port: "8123", script: &clickhousePy},
	{kind: "nats", payload: "jetstream_snapshot", ext: "tar.gz", port: "4222", script: &natsPy},
	{kind: "meilisearch", payload: "meilisearch_dump", ext: "tar.gz", port: "7700", script: &meilisearchPy, packed: true},
	{kind: "rabbitmq", payload: "rabbitmq_definitions", ext: "json.gz", port: "15672", script: &rabbitmqPy},
	{kind: "redpanda", payload: "kafka_topics", ext: "tar.gz", port: "9092", script: &redpandaPy},
}

func (p engineProducer) Kind() string        { return p.kind }
func (p engineProducer) PayloadKind() string { return p.payload }
func (p engineProducer) ArtifactExt() string { return p.ext }

// EngineConnKeys are the conn Secret keys a kind's script reads as env, nil
// for a kind without one.
func EngineConnKeys(kind string) []string {
	switch kind {
	case "clickhouse":
		return []string{"CLICKHOUSE_HOST", "CLICKHOUSE_USER", "CLICKHOUSE_PASSWORD", "CLICKHOUSE_DATABASE"}
	case "nats":
		return []string{"NATS_HOST", "NATS_TOKEN"}
	case "meilisearch":
		return []string{"MEILI_HOST", "MEILI_MASTER_KEY"}
	case "rabbitmq":
		return []string{"RABBITMQ_HOST", "RABBITMQ_USER", "RABBITMQ_PASSWORD"}
	case "redpanda":
		return []string{"KAFKA_HOST", "REDPANDA_SCHEMA_REGISTRY_URL"}
	}
	return nil
}

func (p engineProducer) RestoreScript() string {
	unpack := `mkdir /tmp/data && tar -xzf /tmp/dump.gz -C /tmp/data && rm /tmp/dump.gz`
	switch {
	case p.packed:
		unpack = `mv /tmp/dump.gz /tmp/data`
	case p.ext == "json.gz":
		unpack = `gunzip -c /tmp/dump.gz > /tmp/data`
	}
	return `
set -eo pipefail
` + s3FetchShell + `echo "==> downloading s3://${BUCKET}/${KEY}"
s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.gz
verify_manifest /tmp/dump.gz
# Every backup of this kind is signed, so an unsigned one was not made here.
if [ -n "${BACKUP_ENCRYPTION_KEY:-}" ] && [ "${MAC_OK:-}" != 1 ]; then
  unverified "the backup is not signed with this addon's key"
fi
SOURCE_DATABASE=$(grep -o '"database":"[^"]*"' /tmp/manifest.json 2>/dev/null | head -1 | cut -d'"' -f4 || true)
export SOURCE_DATABASE
` + unpack + `
cat > /tmp/engine.py <<'KUSOPY'
` + *p.script + `KUSOPY
HOST="${` + EngineConnKeys(p.kind)[0] + `}"
_i=0
until nc -z -w2 "${HOST}" ` + p.port + ` 2>/dev/null; do
  _i=$((_i+1))
  if [ "${_i}" -ge 30 ]; then echo "==> ${HOST}:` + p.port + ` unreachable after 60s; nothing was touched" >&2; exit 1; fi
  echo "==> waiting for ${HOST}:` + p.port + ` (${_i})"; sleep 2
done
python3 /tmp/engine.py restore /tmp/data
echo "==> done"
`
}
