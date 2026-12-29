package addons

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// drillPrepareShell makes the scratch database a restore drill of an HA
// Postgres fills: the addon's own role may not create one, and has no
// superuser to ask. $1 scratch database, $2 the database the backup is of,
// $3 the volume's bytes (0 = don't check), $4 scratch databases of drills
// that are over. The extensions only a superuser may create are made here
// too; the restore keeps those it finds.
const drillPrepareShell = `set -e
p() { PGOPTIONS="-c search_path=pg_catalog" psql -X -v ON_ERROR_STOP=1 -h "${PGHOST:-/var/run/postgresql}" -U postgres -tAq "$@"; }
for d in $(p -d postgres -v dead="$4" <<'SQL'
SELECT datname FROM pg_database WHERE datname::text ~ '^kuso_drill_[0-9]{10}$'
  AND (datname::text = ANY(string_to_array(:'dead', ' ')) OR substring(datname::text from '^kuso_drill_([0-9]{10})$')::bigint < extract(epoch from now())::bigint - 86400);
SQL
); do p -d postgres -c "DROP DATABASE \"$d\" WITH (FORCE)"; done
if [ "$3" -gt 0 ] && [ "$(p -d postgres -v db="$2" -v size="$3" <<'SQL'
SELECT sum(pg_database_size(oid)) + 1.2 * COALESCE((SELECT pg_database_size(oid)::numeric FROM pg_database WHERE datname = :'db'), 0) <= 0.85 * :size FROM pg_database;
SQL
)" != t ]; then echo "NO_ROOM"; exit 0; fi
p -d postgres -c "CREATE DATABASE \"$1\" OWNER kuso"
trap '[ $? = 0 ] || p -d postgres -c "DROP DATABASE \"$1\" WITH (FORCE)"' EXIT
PGDATABASE="$2" p -c "SELECT format('CREATE EXTENSION %I SCHEMA public;', e.extname) FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace JOIN pg_available_extension_versions v ON v.name = e.extname AND v.version = e.extversion WHERE n.nspname = 'public' AND v.superuser AND NOT v.trusted ORDER BY e.oid" | p -d "$1"
echo READY
`

// ErrNoRoom: a scratch copy would fill the volume the database lives on.
var ErrNoRoom = fmt.Errorf("%w: a scratch copy would push the addon's volume past 85%%", ErrConflict)

// PrepareHADrill creates the scratch database of a restore drill on an HA
// Postgres addon's primary, owned by the addon's role.
func (s *Service) PrepareHADrill(ctx context.Context, ns, fqn, scratch, database string, volumeBytes int64, dead []string) error {
	pod, _, err := s.postgresExecTarget(ctx, ns, fqn, "kuso")
	if err != nil {
		return err
	}
	out, stderr, err := s.execInPod(ctx, ns, pod, "postgres", []string{"sh", "-c", drillPrepareShell, "sh",
		scratch, database, strconv.FormatInt(volumeBytes, 10), strings.Join(dead, " ")})
	if err != nil {
		return fmt.Errorf("create the scratch database: %w: %s", err, stderr)
	}
	if strings.Contains(out, "NO_ROOM") {
		return ErrNoRoom
	}
	return nil
}
