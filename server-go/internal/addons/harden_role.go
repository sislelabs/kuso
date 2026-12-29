package addons

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// A Postgres addon from before spec.appRole hands its apps the superuser: SQL
// injection or a leaked DATABASE_URL then runs programs in the database pod.
// HardenRole gives it the layout new addons have, in place. The image's
// bootstrap role can't lose SUPERUSER, so it is renamed to postgres and the
// name kuso, with its password, goes to a new plain role that owns the data.

// AnnAppRoleSince, on an addon HardenRole converted, is when that happened: a
// point-in-time restore to before it brings the old roles back.
const AnnAppRoleSince = kube.LabelPrefix + "app-role-since"

const (
	// hardenNewRole owns the data between the copy and the switch;
	// hardenTmpRole does the renaming, which a role can't do to itself, and
	// then stays without rights until the last check passed: a run that
	// stopped before that has to be run again.
	hardenNewRole = "kuso_app_new"
	hardenTmpRole = "kuso_harden_tmp"
	hardenBudget  = 15 * time.Minute

	hardenPlain = "NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
	// hardenPowerful selects the roles (p) that are superuser or as good as.
	// Up to PostgreSQL 15 CREATEROLE may grant itself the pg_* ones.
	hardenPowerful = `SELECT 1 FROM pg_roles p WHERE (p.rolsuper OR p.rolname IN ('pg_execute_server_program', 'pg_read_server_files', 'pg_write_server_files')
  OR p.rolcreaterole AND current_setting('server_version_num')::int < 160000)`
	// hardenRevoke undoes a membership (m). From PostgreSQL 16 a REVOKE only
	// reaches the grants of the grantor it names.
	hardenRevoke = `SELECT format('REVOKE %I FROM %I%s CASCADE', pg_get_userbyid(m.roleid), pg_get_userbyid(m.member),
  CASE WHEN current_setting('server_version_num')::int >= 160000 THEN format(' GRANTED BY %I', pg_get_userbyid(m.grantor)) ELSE '' END) FROM pg_auth_members m`

	hardenUndoFirst = " (undo first, as only the superuser can do that, then run this again)"

	// hardenSeal, in a transaction where kuso is no longer the bootstrap role,
	// takes every way back to superuser from it or fails. postgres has no
	// password from here on, so nobody signs in as it over the network, until
	// HardenRole sets the new one with no old session left to see it.
	hardenSeal = hardenRevoke + ` WHERE m.roleid = 10 \gexec
SELECT 'CREATE ROLE ` + hardenTmpRole + `' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + hardenTmpRole + `') \gexec
ALTER ROLE kuso ` + hardenPlain + `;
ALTER ROLE postgres PASSWORD NULL;
ALTER ROLE ` + hardenTmpRole + ` NOLOGIN ` + hardenPlain + `;
DO $kuso$ DECLARE names text; BEGIN
  SELECT string_agg(r.rolname, ', ') INTO names FROM pg_roles r WHERE r.oid >= 16384
    AND EXISTS (` + hardenPowerful + ` AND pg_has_role(r.oid, p.oid, 'MEMBER'));
  IF names IS NOT NULL THEN
    RAISE EXCEPTION 'these roles still reach superuser rights: %', names;
  END IF;
END $kuso$;
`
	// hardenSessions are the sessions of others that signed in as somebody.
	// Replication sessions run SQL too, and so do the workers of extensions.
	hardenSessions = `pg_stat_activity WHERE usesysid IS NOT NULL AND backend_type <> 'logical replication launcher' AND pid <> pg_backend_pid()`
	// hardenLockdown seals the roles and ends the sessions that signed in
	// while the app was superuser: they keep those rights. No role can change
	// while it runs. It says true when it found nothing to undo; otherwise
	// something may have slipped in before it and it has to run again.
	hardenLockdown = `SET search_path = pg_catalog;
DO $kuso$ BEGIN PERFORM pg_terminate_backend(pid) FROM ` + hardenSessions + `; END $kuso$;
BEGIN;
SET LOCAL lock_timeout = '10s';
LOCK TABLE pg_authid, pg_auth_members IN SHARE ROW EXCLUSIVE MODE;
DO $kuso$ BEGIN
  PERFORM set_config('kuso.clean', (SELECT bool_and(CASE rolname WHEN 'kuso' THEN NOT rolsuper ELSE rolpassword IS NULL END) FROM pg_authid WHERE rolname IN ('kuso', 'postgres'))::text, true);
END $kuso$;
HARDEN_SEAL
DO $kuso$ BEGIN
  FOR i IN 1..100 LOOP
    PERFORM pg_stat_clear_snapshot();
    IF EXISTS (SELECT 1 FROM ` + hardenSessions + ` AND usesysid = 10) THEN PERFORM set_config('kuso.clean', 'false', true); END IF;
    PERFORM pg_terminate_backend(pid) FROM ` + hardenSessions + ` AND (usesysid = 10 OR backend_start < now());
    PERFORM pg_sleep(0.1);
    PERFORM pg_stat_clear_snapshot();
    IF NOT EXISTS (SELECT 1 FROM ` + hardenSessions + ` AND (usesysid = 10 OR backend_start < now())) THEN RETURN; END IF;
  END LOOP;
  RAISE EXCEPTION 'sessions from before the switch do not end';
END $kuso$;
SELECT current_setting('kuso.clean');
COMMIT;
`
)

// HardenRoleLoss is one thing the apps can do now and could not afterwards.
type HardenRoleLoss struct {
	What  string   `json:"what"`
	Names []string `json:"names,omitempty"`
}

// HardenRoleReport says what HardenRole did, or with DryRun would do.
type HardenRoleReport struct {
	DryRun bool `json:"dryRun"`
	// State before the call: superuser (apps are superuser) or plain.
	State     string           `json:"state"`
	Changed   bool             `json:"changed"`
	Databases []string         `json:"databases,omitempty"`
	Objects   int              `json:"objects"`
	Loses     []HardenRoleLoss `json:"loses"`
	// Blocked says what has to change first; nothing runs until then.
	Blocked string `json:"blocked,omitempty"`
	Message string `json:"message"`
}

// HardenRoleOptions tune HardenRole. Undo makes the app's role a superuser
// again.
type HardenRoleOptions struct {
	DryRun bool
	Undo   bool
}

// hardenInventory is what one database holds of the bootstrap role (oid 10).
type hardenInventory struct {
	Objects           int      `json:"objects"`
	Extensions        []string `json:"extensions"`
	Untrusted         []string `json:"untrusted"`
	SecurityDefiner   []string `json:"securityDefiner"`
	ForcedRLS         []string `json:"forcedRLS"`
	EventTriggers     []string `json:"eventTriggers"`
	FiringTriggers    []string `json:"firingTriggers"`
	Superusers        []string `json:"superusers"`
	AllTables         []string `json:"allTables"`
	Subscriptions     []string `json:"subscriptions"`
	Foreign           []string `json:"foreign"`
	OthersObjects     []string `json:"othersObjects"`
	ReplicationSlots  []string `json:"replicationSlots"`
	OtherRoles        []string `json:"otherRoles"`
	SuperuserSettings []string `json:"superuserSettings"`
}

// hardenOwned lists everything in the current database the bootstrap role
// owns and a plain role can own. Members of extensions stay with it.
const hardenOwned = `
SELECT x.c, x.oid FROM (
  SELECT 'pg_namespace'::regclass AS c, oid, nspowner AS ow FROM pg_namespace WHERE nspname !~ '^pg_'
  UNION ALL SELECT 'pg_class'::regclass, r.oid, relowner FROM pg_class r WHERE relkind IN ('r','p','v','m','f','S') AND relpersistence <> 't'
    AND NOT (relkind = 'S' AND EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = r.oid AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a','i')))
  UNION ALL SELECT 'pg_proc'::regclass, oid, proowner FROM pg_proc WHERE NOT EXISTS (SELECT 1 FROM pg_event_trigger t WHERE t.evtfoid = pg_proc.oid)
  UNION ALL SELECT 'pg_type'::regclass, t.oid, typowner FROM pg_type t WHERE typtype IN ('e','d','r') OR (typtype = 'b' AND typcategory <> 'A')
    OR (typtype = 'c' AND EXISTS (SELECT 1 FROM pg_class r WHERE r.oid = t.typrelid AND r.relkind = 'c'))
  UNION ALL SELECT 'pg_collation'::regclass, oid, collowner FROM pg_collation
  UNION ALL SELECT 'pg_conversion'::regclass, oid, conowner FROM pg_conversion
  UNION ALL SELECT 'pg_operator'::regclass, oid, oprowner FROM pg_operator
  UNION ALL SELECT 'pg_opclass'::regclass, oid, opcowner FROM pg_opclass
  UNION ALL SELECT 'pg_opfamily'::regclass, oid, opfowner FROM pg_opfamily
  UNION ALL SELECT 'pg_ts_config'::regclass, oid, cfgowner FROM pg_ts_config
  UNION ALL SELECT 'pg_ts_dict'::regclass, oid, dictowner FROM pg_ts_dict
  UNION ALL SELECT 'pg_statistic_ext'::regclass, oid, stxowner FROM pg_statistic_ext
  UNION ALL SELECT 'pg_foreign_server'::regclass, oid, srvowner FROM pg_foreign_server
  UNION ALL SELECT 'pg_publication'::regclass, oid, pubowner FROM pg_publication WHERE NOT puballtables
  UNION ALL SELECT 'pg_largeobject'::regclass, oid, lomowner FROM pg_largeobject_metadata
) x
WHERE x.ow = 10 AND (x.oid >= 16384 OR x.c = 'pg_largeobject'::regclass) -- an app picks a large object's number
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = x.c AND d.objid = x.oid AND d.deptype = 'e')`

const hardenInventorySQL = `
SELECT json_build_object(
  'objects', (SELECT count(*) FROM (` + hardenOwned + `) o),
  'extensions', (SELECT coalesce(json_agg(e.extname ORDER BY 1), '[]') FROM pg_extension e
     WHERE e.extname <> 'plpgsql' AND NOT coalesce((SELECT bool_or(v.trusted) FROM pg_available_extension_versions v WHERE v.name = e.extname), false)),
  'untrusted', (SELECT coalesce(json_agg(p.oid::regprocedure::text ORDER BY 1), '[]') FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang
     WHERE p.oid >= 16384 AND p.proowner = 10 AND NOT l.lanpltrusted AND l.lanname NOT IN ('internal')
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')),
  'securityDefiner', (SELECT coalesce(json_agg(p.oid::regprocedure::text ORDER BY 1), '[]') FROM pg_proc p
     WHERE p.oid >= 16384 AND p.proowner = 10 AND p.prosecdef
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')),
  'forcedRLS', (SELECT coalesce(json_agg(oid::regclass::text ORDER BY 1), '[]') FROM pg_class WHERE relowner = 10 AND relrowsecurity AND relforcerowsecurity),
  'superusers', (SELECT coalesce(json_agg(rolname ORDER BY 1), '[]') FROM pg_roles r WHERE r.oid >= 16384 AND r.rolname NOT IN ('kuso', '` + hardenNewRole + `', '` + hardenTmpRole + `')
     AND EXISTS (` + hardenPowerful + ` AND p.oid <> 10 AND p.rolname NOT IN ('kuso', '` + hardenNewRole + `') AND pg_has_role(r.oid, p.oid, 'MEMBER')
       AND (p.oid = r.oid OR NOT (pg_has_role(r.oid, 'kuso', 'MEMBER') AND pg_has_role('kuso', p.oid, 'MEMBER'))))), -- those go with kuso's own
  'firingTriggers', (SELECT coalesce(json_agg(evtname ORDER BY 1), '[]') FROM pg_event_trigger e WHERE evtenabled <> 'D'
     AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_event_trigger'::regclass AND d.objid = e.oid AND d.deptype = 'e')),
  'eventTriggers', (SELECT coalesce(json_agg(evtname ORDER BY 1), '[]') FROM pg_event_trigger e
     WHERE NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_event_trigger'::regclass AND d.objid = e.oid AND d.deptype = 'e')),
  'allTables', (SELECT coalesce(json_agg(pubname ORDER BY 1), '[]') FROM pg_publication WHERE puballtables),
  'subscriptions', (SELECT coalesce(json_agg(subname ORDER BY 1), '[]') FROM pg_subscription WHERE subdbid = (SELECT oid FROM pg_database WHERE datname = current_database())),
  'foreign', (SELECT coalesce(json_agg(srvname ORDER BY 1), '[]') FROM pg_foreign_server),
  'othersObjects', (SELECT coalesce(json_agg(DISTINCT pg_get_userbyid(relowner)), '[]') FROM pg_class WHERE oid >= 16384 AND relowner <> 10 AND pg_get_userbyid(relowner) NOT IN ('kuso', '` + hardenNewRole + `') AND relkind IN ('r','p','v','m','S')),
  'replicationSlots', (SELECT coalesce(json_agg(slot_name ORDER BY 1), '[]') FROM pg_replication_slots WHERE database = current_database()),
  'otherRoles', (SELECT coalesce(json_agg(rolname ORDER BY 1), '[]') FROM pg_roles WHERE oid >= 16384 AND rolname NOT IN ('kuso', 'postgres', '` + hardenNewRole + `', '` + hardenTmpRole + `')),
  'superuserSettings', (SELECT coalesce(json_agg(DISTINCT split_part(c, '=', 1)), '[]') FROM pg_db_role_setting s, unnest(s.setconfig) c
     WHERE s.setrole = 10 AND split_part(c, '=', 1) IN (SELECT name FROM pg_settings WHERE context = 'superuser'))
)`

// hardenLosses words what the inventories found.
func hardenLosses(inv []hardenInventory) []HardenRoleLoss {
	out := []HardenRoleLoss{{What: "Running programs and reading or writing files in the database pod (COPY ... PROGRAM, pg_read_file), which is the point"}}
	add := func(what string, pick func(hardenInventory) []string) {
		var names []string
		for _, i := range inv {
			names = append(names, pick(i)...)
		}
		slices.Sort(names)
		if names = slices.Compact(names); len(names) > 0 {
			out = append(out, HardenRoleLoss{What: what, Names: names})
		}
	}
	add("Creating, updating or dropping these extensions; they keep working. A migration that runs CREATE EXTENSION IF NOT EXISTS for one still passes", func(i hardenInventory) []string { return i.Extensions })
	add("Creating or replacing functions in an untrusted language; these keep working", func(i hardenInventory) []string { return i.Untrusted })
	add("SECURITY DEFINER functions that relied on superuser rights: they run as the plain role now", func(i hardenInventory) []string { return i.SecurityDefiner })
	add("Bypassing row security on tables that force it: their policies now apply to the app", func(i hardenInventory) []string { return i.ForcedRLS })
	add("Changing or enabling these event triggers", func(i hardenInventory) []string { return i.EventTriggers })
	add("Changing these FOR ALL TABLES publications; they keep publishing", func(i hardenInventory) []string { return i.AllTables })
	add("Changing these subscriptions; they keep replicating", func(i hardenInventory) []string { return i.Subscriptions })
	add("Creating foreign data wrappers, and reading through one without a user mapping that has a password", func(i hardenInventory) []string { return i.Foreign })
	add("Logical replication: a reader of these slots (change data capture) that signs in as kuso stops", func(i hardenInventory) []string { return i.ReplicationSlots })
	add("Creating or changing roles, and seeing tables these roles own unless they grant it", func(i hardenInventory) []string { return append(slices.Clone(i.OtherRoles), i.OthersObjects...) })
	add("Role settings only a superuser may set; they are not carried over", func(i hardenInventory) []string { return i.SuperuserSettings })
	return append(out, HardenRoleLoss{What: "Creating databases and roles, reading other sessions' queries, and superuser-only settings such as session_replication_role (pg_restore --disable-triggers, some fixtures loaders)"})
}

// hardenBlocked names what would leave the app a way back to superuser. An
// event trigger fires in kuso's own superuser sessions, and what its function
// calls belongs to the app afterwards. Another powerful role was made by the
// app's old one, so its password may be known too.
func hardenBlocked(inv []hardenInventory) string {
	var triggers, supers []string
	for _, i := range inv {
		triggers = append(triggers, i.FiringTriggers...)
		supers = append(supers, i.Superusers...)
	}
	var out []string
	if len(triggers) > 0 {
		out = append(out, "drop these event triggers or disable them (ALTER EVENT TRIGGER ... DISABLE), as they would run the app's code as the superuser: "+strings.Join(triggers, ", "))
	}
	if slices.Sort(supers); len(supers) > 0 {
		out = append(out, "drop these other roles, or take from them what makes them superuser or lets them become it (SUPERUSER, membership in such a role or in pg_execute_server_program, pg_read_server_files or pg_write_server_files, and up to PostgreSQL 15 CREATEROLE): "+strings.Join(slices.Compact(supers), ", "))
	}
	return strings.Join(out, "; ")
}

// HardenRole makes the app's role of a single-node Postgres addon a plain one.
// Admins run it per addon; nothing calls it by itself.
func (s *Service) HardenRole(ctx context.Context, project, name string, opts HardenRoleOptions) (*HardenRoleReport, error) {
	a, err := s.GetOwned(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if err := hardenable(a); err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	pod := a.Name + "-0"
	db := firstNonEmpty(a.Spec.Database, a.Spec.Project)
	if conn := s.secretValue(ctx, ns, connSecretName(a.Name), "POSTGRES_DB"); len(conn) > 0 {
		db = string(conn)
	}
	h := &hardener{s: s, ns: ns, pod: pod}
	if err := h.findSuperuser(ctx); err != nil {
		return nil, err
	}
	rep := &HardenRoleReport{DryRun: opts.DryRun, State: "plain", Loses: []HardenRoleLoss{}}
	if h.appIsSuper {
		rep.State = "superuser"
	}
	switch {
	case opts.Undo && !h.converted:
		rep.Message = "the app's role is a superuser already; nothing to undo"
		return rep, nil
	case opts.Undo && h.appIsSuper:
		rep.Message = "already undone: the app's role is a superuser"
		return rep, nil
	case opts.Undo && opts.DryRun:
		rep.Message = "would make the app's role a superuser again. Nothing restarts"
		return rep, nil
	case !opts.Undo && !h.appIsSuper && !h.unfinished && a.Spec.AppRole:
		rep.Message = "the app's role is no superuser; nothing to do"
		return rep, nil
	}
	dbs, err := h.lines(ctx, "postgres", `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname`)
	if err != nil {
		return nil, err
	}
	if !opts.Undo {
		inv, err := h.inventories(ctx, dbs)
		if err != nil {
			return nil, err
		}
		for _, i := range inv {
			rep.Objects += i.Objects
		}
		rep.Databases, rep.Loses, rep.Blocked = dbs, hardenLosses(inv), hardenBlocked(inv)
	}
	if rep.Blocked != "" {
		if !h.appIsSuper {
			rep.Blocked += hardenUndoFirst
		}
		if !opts.DryRun {
			return nil, fmt.Errorf("%w: %s", ErrConflict, rep.Blocked)
		}
		rep.Message = "can't be converted yet: " + rep.Blocked
		return rep, nil
	}
	if opts.DryRun {
		rep.Message = fmt.Sprintf("would make kuso a plain role that owns the %d objects of %s. The database restarts once (some seconds without it). Password and DATABASE_URL stay the same", rep.Objects, strings.Join(dbs, ", "))
		if h.converted {
			rep.Message = "would make the app's role a plain one again. Open connections are closed once; nothing restarts"
		}
		return rep, nil
	}

	ctx, cancel := detachedChange(ctx, hardenBudget)
	defer cancel()
	ctx, done, err := s.beginOp(ctx, ns, a.Name, addonop.Migrate, hardenBudget)
	if err != nil {
		return nil, err
	}
	defer done()
	rep.Changed = true
	// The passwords themselves never leave this process: argv, statement logs
	// and pg_stat_activity would keep them.
	adminPw, err := s.ensureAdminSecret(ctx, ns, a)
	if err != nil {
		return nil, err
	}
	admin, err := scramVerifier(adminPw)
	if err != nil {
		return nil, err
	}
	if opts.Undo {
		if _, err := h.psql(ctx, "postgres", `BEGIN; ALTER ROLE kuso SUPERUSER; ALTER ROLE postgres PASSWORD '`+admin+`'; DROP ROLE IF EXISTS `+hardenTmpRole+`; COMMIT;`); err != nil {
			return nil, err
		}
		rep.Message = "the app's role is a superuser again. Harden it once more with the same command without --undo"
		return rep, nil
	}
	if !h.converted {
		appPw := string(s.secretValue(ctx, ns, connSecretName(a.Name), "POSTGRES_PASSWORD"))
		if appPw == "" {
			return nil, fmt.Errorf("%w: %s holds no password; run repair-password first", ErrConflict, connSecretName(a.Name))
		}
		app, err := scramVerifier(appPw)
		if err != nil {
			return nil, err
		}
		if err := h.convert(ctx, db, dbs, app); err != nil {
			return nil, err
		}
	}
	if err := h.lockdown(ctx); err != nil {
		return nil, fmt.Errorf("the switch is not finished; run this again, or --undo: %w", err)
	}
	inv, err := h.inventories(ctx, dbs)
	if err != nil {
		return nil, err
	}
	if b := hardenBlocked(inv); b != "" {
		return nil, fmt.Errorf("%w: the app's role is plain now, but this appeared during the switch: %s%s", ErrConflict, b, hardenUndoFirst)
	}
	// What an app created in another database during the switch, and all of it
	// when an earlier run stopped here.
	for _, d := range dbs {
		if err := h.transfer(ctx, d, "kuso"); err != nil {
			return nil, fmt.Errorf("the app's role is plain now, but %s still has objects it doesn't own; run this again: %w", d, err)
		}
	}
	if _, err := h.psql(ctx, "postgres", `BEGIN; ALTER ROLE postgres PASSWORD '`+admin+`'; DROP ROLE IF EXISTS `+hardenTmpRole+`; COMMIT;`); err != nil {
		return nil, fmt.Errorf("the app's role is plain now, but the superuser has no password yet; run this again: %w", err)
	}
	rep.Message = "the app's role is a plain one again"
	if !a.Spec.AppRole {
		_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, a.Name, func(cur *kube.KusoAddon) error {
			cur.Spec.AppRole = true
			metav1.SetMetaDataAnnotation(&cur.ObjectMeta, AnnAppRoleSince, time.Now().UTC().Format(pitr.TimeFormat))
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%w: the roles are switched but the addon could not be updated; run this again: %w", ErrConflict, err)
		}
		rep.Message = fmt.Sprintf("kuso is a plain role now and owns the data; the superuser is postgres, with its password in %s%s. The database restarts to pick that up", a.Name, adminSecretSuffix)
	}
	return rep, nil
}

func hardenable(a *kube.KusoAddon) error {
	why := ""
	switch {
	case a.Spec.Kind != "postgres":
		why = "only postgres addons have this; this one is " + a.Spec.Kind
	case a.Spec.External != nil:
		why = "its roles are the provider's"
	case a.Spec.UseInstanceAddon != "", a.Spec.HA:
		why = "its app role is no superuser"
	case a.Spec.Project == "kuso-instance":
		why = "the shared server's role creates the databases of its projects"
	case a.Spec.Stopped:
		why = "it is stopped"
	case a.PITREnabled():
		why = "turn point-in-time recovery off first and on again afterwards: a restore needs an archive that starts with the new roles"
	case a.Spec.RestoreFrom != nil && !a.Spec.RestoreFrom.Finished:
		why = "a restore into it is not finished"
	}
	if why != "" {
		return fmt.Errorf("%w: %s", ErrInvalid, why)
	}
	return nil
}

// ensureAdminSecret returns the superuser's password, kept in <fqn>-admin
// before the database learns it. The chart takes the Secret over.
func (s *Service) ensureAdminSecret(ctx context.Context, ns string, a *kube.KusoAddon) (string, error) {
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	name := a.Name + adminSecretSuffix
	sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err == nil && len(sec.Data["ADMIN_PASSWORD"]) > 0 {
		return string(sec.Data["ADMIN_PASSWORD"]), nil
	}
	if err == nil {
		return "", fmt.Errorf("%w: Secret %s exists and holds no ADMIN_PASSWORD", ErrConflict, name)
	}
	if !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("read %s: %w", name, err)
	}
	pw, err := randString(32)
	if err != nil {
		return "", err
	}
	sec = newGeneratedSecret(ns, a.Name, adminSecretSuffix, a.Spec)
	sec.Data = map[string][]byte{"ADMIN_USER": []byte("postgres"), "ADMIN_PASSWORD": []byte(pw)}
	if _, err := s.Kube.CreateProjectSecret(ctx, ns, sec); err != nil {
		return "", fmt.Errorf("create %s: %w", name, err)
	}
	return pw, nil
}

// hardener runs psql in the addon's pod over the local socket, which the
// image trusts.
type hardener struct {
	s       *Service
	ns, pod string
	// super is the bootstrap role's current name.
	super string
	// converted: the bootstrap role has given up the name kuso.
	converted  bool
	appIsSuper bool
	// unfinished: an earlier run stopped after making the role plain.
	unfinished bool
}

func (h *hardener) run(ctx context.Context, user, db, sql string) (string, error) {
	// event_triggers is off so that none planted meanwhile, on signing in or
	// on a statement here, runs the app's code as the superuser.
	out, stderr, err := h.s.execInPodStdin(ctx, h.ns, h.pod, "postgres", []string{"env", pinnedSearchPath, "sh", "-c",
		`if [ "$1" != kuso ] && [ "$(cat "$PGDATA/PG_VERSION")" -ge 17 ]; then PGOPTIONS="$PGOPTIONS -c event_triggers=off"; fi
exec psql -X -q -At -v ON_ERROR_STOP=1 -h /var/run/postgresql -U "$1" -d "$2" -f -`, "sh", user, db}, sql)
	if err != nil {
		return "", fmt.Errorf("%w: psql in %s: %w: %s", ErrConflict, h.pod, err, strings.TrimSpace(redactPasswords(stderr)))
	}
	return strings.TrimSpace(out), nil
}

func (h *hardener) psql(ctx context.Context, db, sql string) (string, error) {
	return h.run(ctx, h.super, db, sql)
}

func (h *hardener) lines(ctx context.Context, db, sql string) ([]string, error) {
	out, err := h.psql(ctx, db, sql)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

func (h *hardener) findSuperuser(ctx context.Context) error {
	const q = `SELECT (SELECT rolname FROM pg_roles WHERE oid = 10), (SELECT rolsuper FROM pg_roles WHERE rolname = 'kuso'), EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'postgres'), EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + hardenTmpRole + `')`
	out, err := h.run(ctx, "kuso", "postgres", q)
	if err != nil {
		return err
	}
	f := strings.Split(out, "|")
	if len(f) != 4 || f[0] != "kuso" && f[0] != "postgres" {
		return fmt.Errorf("%w: unexpected roles in %s: %q", ErrConflict, h.pod, out)
	}
	h.super, h.converted, h.appIsSuper, h.unfinished = f[0], f[0] == "postgres", f[1] == "t", f[3] == "t"
	if !h.converted && f[2] == "t" {
		return fmt.Errorf("%w: there is a role named postgres in this database already; rename or drop it first", ErrConflict)
	}
	return nil
}

func (h *hardener) inventories(ctx context.Context, dbs []string) ([]hardenInventory, error) {
	out := make([]hardenInventory, 0, len(dbs))
	for _, d := range dbs {
		raw, err := h.psql(ctx, d, hardenInventorySQL)
		if err != nil {
			return nil, err
		}
		var i hardenInventory
		if err := json.Unmarshal([]byte(raw), &i); err != nil {
			return nil, fmt.Errorf("read what %s holds: %w", d, err)
		}
		out = append(out, i)
	}
	return out, nil
}

func hardenRevokePowerfulFrom(role string) string {
	return hardenRevoke + ` WHERE pg_get_userbyid(m.member) = '` + role + `' AND EXISTS (` + hardenPowerful + ` AND pg_has_role(m.roleid, p.oid, 'MEMBER')) \gexec
`
}

// lockdown runs hardenLockdown until it finds nothing to undo.
func (h *hardener) lockdown(ctx context.Context) error {
	for range 5 {
		out, err := h.psql(ctx, "postgres", strings.Replace(hardenLockdown, "HARDEN_SEAL", hardenRevokePowerfulFrom("kuso")+hardenSeal, 1))
		if err != nil {
			return err
		}
		if out == "true" {
			return nil
		}
	}
	return fmt.Errorf("%w: somebody keeps signing in as the superuser", ErrConflict)
}

// scramVerifier is what PostgreSQL stores for pw, so that pw itself need not
// be sent.
func scramVerifier(pw string) (string, error) {
	for _, c := range []byte(pw) {
		if c < 0x20 || c > 0x7e {
			return "", fmt.Errorf("%w: the password has characters outside ASCII; give the addon a new one with rotate-password first", ErrConflict)
		}
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return scramVerifierWith(pw, salt)
}

// pgPasswordLiteral is what follows PASSWORD in the SQL that gives a role pw:
// a verifier, or pw itself where only PostgreSQL can normalise it.
func pgPasswordLiteral(pw string) string {
	if v, err := scramVerifier(pw); err == nil {
		return "'" + v + "'"
	}
	return "'" + strings.ReplaceAll(pw, "'", "''") + "'"
}

func scramVerifierWith(pw string, salt []byte) (string, error) {
	const iterations = 4096
	salted, err := pbkdf2.Key(sha256.New, pw, salt, iterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("derive password verifier: %w", err)
	}
	mac := func(msg string) []byte {
		m := hmac.New(sha256.New, salted)
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(stored[:]), b64(mac("Server Key"))), nil
}

// transfer gives to everything the bootstrap role owns in db. Each object is
// its own transaction: a big database has more of them than one can lock.
func (h *hardener) transfer(ctx context.Context, db, to string) error {
	_, err := h.psql(ctx, db, `SET lock_timeout = '10s';
`+transferSQL(to)+` \gexec
SELECT 'ALTER SCHEMA public OWNER TO `+to+`' FROM pg_namespace WHERE nspname = 'public' AND nspowner IN (10, (SELECT oid FROM pg_roles WHERE rolname = 'pg_database_owner')) \gexec
`)
	return err
}

func transferSQL(to string) string {
	return `SELECT format('ALTER %s %s OWNER TO ` + to + `', CASE i.type WHEN 'statistics object' THEN 'STATISTICS' ELSE upper(i.type) END, i.identity)
FROM (` + hardenOwned + `) o, LATERAL pg_identify_object(o.c, o.oid, 0) i`
}

// convert switches the roles. The data goes to the new role first, while the
// app still is a superuser and notices nothing; the switch itself, with what
// was created since, is one transaction.
func (h *hardener) convert(ctx context.Context, db string, dbs []string, appVerifier string) error {
	// One that is there already may have a password the app knows.
	setup := `DROP ROLE IF EXISTS ` + hardenTmpRole + `;
CREATE ROLE ` + hardenTmpRole + ` LOGIN SUPERUSER;
SELECT 'CREATE ROLE ` + hardenNewRole + ` NOLOGIN ` + hardenPlain + `' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + hardenNewRole + `') \gexec
`
	if _, err := h.psql(ctx, "postgres", setup); err != nil {
		return err
	}
	for _, d := range dbs {
		if err := h.transfer(ctx, d, hardenNewRole); err != nil {
			return fmt.Errorf("nothing has changed for the app; try again when the database is quieter: %w", err)
		}
	}
	// COMMIT is the last statement: with ON_ERROR_STOP an error before it
	// leaves everything as it was.
	_, err := h.run(ctx, hardenTmpRole, db, `BEGIN;
SET LOCAL lock_timeout = '10s';
`+transferSQL(hardenNewRole)+` \gexec
-- settings, memberships and default privileges of the old role
SELECT format('SELECT set_config(%L, %L, true)', split_part(c, '=', 1), substr(c, strpos(c, '=') + 1)),
       format('ALTER ROLE `+hardenNewRole+`%s SET %I FROM CURRENT', CASE WHEN s.setdatabase = 0 THEN '' ELSE format(' IN DATABASE %I', (SELECT datname FROM pg_database WHERE oid = s.setdatabase)) END, split_part(c, '=', 1))
FROM pg_db_role_setting s, unnest(s.setconfig) c WHERE s.setrole = 10
  AND NOT EXISTS (SELECT 1 FROM pg_settings g WHERE g.name = split_part(c, '=', 1) AND g.context <> 'user') \gexec
SET LOCAL search_path = pg_catalog;
SET LOCAL statement_timeout = 0;
`+hardenRevokePowerfulFrom(hardenNewRole)+`SELECT format('GRANT %I TO `+hardenNewRole+`', pg_get_userbyid(roleid)) FROM pg_auth_members m WHERE member = 10 AND roleid <> (SELECT oid FROM pg_roles WHERE rolname = '`+hardenNewRole+`')
  AND NOT EXISTS (`+hardenPowerful+` AND pg_has_role(m.roleid, p.oid, 'MEMBER')) \gexec
SELECT format('GRANT `+hardenNewRole+` TO %I', pg_get_userbyid(member)) FROM pg_auth_members WHERE roleid = 10 \gexec
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE `+hardenNewRole+` %s GRANT %s ON %s TO %s', CASE WHEN d.defaclnamespace = 0 THEN '' ELSE format('IN SCHEMA %I', d.defaclnamespace::regnamespace::text) END,
  x.privilege_type, CASE d.defaclobjtype WHEN 'r' THEN 'TABLES' WHEN 'S' THEN 'SEQUENCES' WHEN 'f' THEN 'FUNCTIONS' WHEN 'T' THEN 'TYPES' WHEN 'n' THEN 'SCHEMAS' END,
  CASE WHEN x.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(x.grantee)) END)
FROM pg_default_acl d, aclexplode(d.defaclacl) x WHERE d.defaclrole = 10 AND x.grantee <> 10 AND d.defaclobjtype IN ('r','S','f','T','n') \gexec
SELECT format('ALTER DATABASE %I OWNER TO `+hardenNewRole+`', datname) FROM pg_database WHERE datdba = 10 AND NOT datistemplate AND datname <> 'postgres' \gexec
ALTER SCHEMA public OWNER TO `+hardenNewRole+`;
-- A client that can't do SCRAM has an md5 password. Renaming clears those.
DO $kuso$ BEGIN PERFORM set_config('kuso.md5', coalesce((SELECT rolpassword FROM pg_authid WHERE oid = 10 AND rolpassword LIKE 'md5%'), ''), true); END $kuso$;
ALTER ROLE kuso RENAME TO postgres;
ALTER ROLE `+hardenNewRole+` RENAME TO kuso;
-- Attributes again: the role may have been there before this ran.
ALTER ROLE kuso `+hardenPlain+` LOGIN PASSWORD '`+appVerifier+`';
DO $kuso$ BEGIN
  IF current_setting('kuso.md5') <> '' THEN EXECUTE format('ALTER ROLE kuso PASSWORD %L', current_setting('kuso.md5')); END IF;
END $kuso$;
`+hardenSeal+`COMMIT;
`)
	if err != nil {
		return fmt.Errorf("the switch was rolled back and nothing has changed for the app: %w", err)
	}
	h.super, h.converted, h.appIsSuper = "postgres", true, false
	return nil
}

// redactPasswords blanks the literals psql quotes back in an error.
func redactPasswords(s string) string {
	lines := strings.Split(s, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(l string) bool { return strings.Contains(l, "PASSWORD") }), "\n")
}

// restoredAppRole is the role layout a restore of src to target brings back.
func restoredAppRole(src *kube.KusoAddon, target string) bool {
	since, err := time.Parse(pitr.TimeFormat, src.Annotations[AnnAppRoleSince])
	if err != nil {
		return src.Spec.AppRole
	}
	at, err := time.Parse(pitr.TimeFormat, target)
	return src.Spec.AppRole && (err != nil || !at.Before(since))
}
