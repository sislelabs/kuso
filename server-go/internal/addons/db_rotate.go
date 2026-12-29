package addons

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/exec"

	"kuso/server/internal/kube"
)

// adminSecretSuffix names the Secret holding an appRole addon's superuser
// password (kusoaddon.adminSecret in the chart).
const adminSecretSuffix = "-admin"

// newAddonGetsAppRole: only a native single-node postgres or a mysql that
// kuso provisions itself gets the non-superuser app role. An env-scoped clone
// (preview, named env) follows its source: the dump of a source whose conn
// user is a superuser may need one to replay.
func newAddonGetsAppRole(req CreateAddonRequest, isExternal bool) bool {
	if isExternal || req.UseInstanceAddon != "" || (req.ExtraLabels[kube.LabelEnv] != "" && !req.CloneAppRole) {
		return false
	}
	switch req.Kind {
	case "postgres":
		return !req.HA
	case "mysql":
		return true
	}
	return false
}

// DBRotateResult is what a password rotation reports back.
type DBRotateResult struct {
	User string `json:"user"`
	// RootRotated: a mysql addon created before appRole shared its root
	// password with the app user, so root moved to the new password too.
	RootRotated bool   `json:"rootRotated"`
	Message     string `json:"message"`
}

// dbPasswordKeys lists, per kind, the conn Secret key holding the password
// and the URL keys that embed it (postgres.yaml / mysql.yaml).
var dbPasswordKeys = map[string]struct {
	user, pass string
	urls       []string
}{
	"postgres": {"POSTGRES_USER", "POSTGRES_PASSWORD", []string{"DATABASE_URL", "DIRECT_URL", "POOLER_URL"}},
	"mysql":    {"MYSQL_USER", "MYSQL_PASSWORD", []string{"MYSQL_URL", "DATABASE_URL"}},
}

// rotatedConnData returns conn data with the password swapped for newPw in
// the password key and in every URL key that carries it. A URL key that is
// set but does not embed the current password means the Secret has drifted
// from what the chart renders; refusing then beats writing half a rotation.
func rotatedConnData(kind string, data map[string][]byte, newPw string) (map[string][]byte, error) {
	keys, ok := dbPasswordKeys[kind]
	if !ok {
		return nil, fmt.Errorf("%w: password rotation supports postgres and mysql", ErrInvalid)
	}
	oldPw := string(data[keys.pass])
	if oldPw == "" || len(data[keys.user]) == 0 {
		return nil, fmt.Errorf("%w: conn secret lacks %s/%s", ErrInvalid, keys.user, keys.pass)
	}
	out := make(map[string][]byte, len(data))
	for k, v := range data {
		out[k] = v
	}
	out[keys.pass] = []byte(newPw)
	oldFrag := ":" + url.QueryEscape(oldPw) + "@"
	newFrag := ":" + url.QueryEscape(newPw) + "@"
	for _, k := range keys.urls {
		v := string(data[k])
		if v == "" {
			continue
		}
		if !strings.Contains(v, oldFrag) {
			return nil, fmt.Errorf("%w: %s in the conn secret does not carry the current password; run repair-password or recreate the key before rotating", ErrConflict, k)
		}
		out[k] = []byte(strings.Replace(v, oldFrag, newFrag, 1))
	}
	return out, nil
}

// RotateDBPassword gives a native postgres or mysql addon's app user a new
// password: recorded first (credential_change.go), then the database, then
// the conn Secret, then a restart of the pooler and of every env reading it.
func (s *Service) RotateDBPassword(ctx context.Context, project, name string) (*DBRotateResult, error) {
	a, err := s.GetOwned(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if a.Spec.External != nil || a.Spec.UseInstanceAddon != "" {
		return nil, fmt.Errorf("%w: external and instance-shared addons rotate through resync-external / resync-instance", ErrInvalid)
	}
	switch {
	case a.Spec.Kind == "postgres" && a.Spec.HA:
		return nil, fmt.Errorf("%w: password rotation does not cover HA (CloudNativePG) postgres yet", ErrInvalid)
	case a.Spec.Kind == "postgres" && a.Spec.PasswordSecret != nil:
		return nil, fmt.Errorf("%w: this addon takes its password from Secret %s; rotate that Secret, then run repair-password", ErrInvalid, a.Spec.PasswordSecret.Name)
	case a.Spec.Kind != "postgres" && a.Spec.Kind != "mysql":
		return nil, fmt.Errorf("%w: password rotation supports postgres and mysql, not %s", ErrInvalid, a.Spec.Kind)
	}
	ns := s.nsFor(ctx, project)
	ctx, cancel := detachedChange(ctx, dbChangeBudget)
	defer cancel()
	for {
		ch, err := s.beginCredentialChange(ctx, ns, a.Name, credentialKindDB, a, dbChangeBudget, func() (map[string][]byte, error) {
			conn, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecretName(a.Name), metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("%w: %s is missing; put it back first with: kuso project addon repair-password %s %s", ErrConflict, connSecretName(a.Name), project, ShortName(project, a.Name))
			}
			if err != nil {
				return nil, fmt.Errorf("read conn secret: %w", err)
			}
			newPw, err := randString(32)
			if err != nil {
				return nil, err
			}
			if _, err := rotatedConnData(a.Spec.Kind, conn.Data, newPw); err != nil {
				return nil, err
			}
			return map[string][]byte{credKeyNew: []byte(newPw), credKeyOld: conn.Data[dbPasswordKeys[a.Spec.Kind].pass]}, nil
		})
		if err != nil {
			return nil, err
		}
		res, err := s.applyDBPassword(ctx, ch, a, ns)
		if err != nil || res != nil {
			return res, err
		}
		// Only an interrupted repair was left to finish; now rotate.
	}
}

// applyDBPassword drives a recorded password change to the point where the
// database and the conn Secret agree, and drops the record. Safe to repeat
// from any point. The conn Secret wins over the record when something else
// rewrote it meanwhile. A nil result means no password changed (a repair).
func (s *Service) applyDBPassword(ctx context.Context, ch *credentialChange, a *kube.KusoAddon, ns string) (*DBRotateResult, error) {
	connName := connSecretName(a.Name)
	userKey, passKey, _ := passwordKeys(a.Spec.Kind)
	newPw, oldPw := ch.get(credKeyNew), ch.get(credKeyOld)
	repair := newPw == oldPw
	stop := ch.release
	if repair && ch.get(credKeyPending) == "" {
		stop = ch.finish // nothing to carry over; the next repair starts again
	}
	conn, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connName, metav1.GetOptions{})
	if err != nil {
		stop(ctx)
		return nil, fmt.Errorf("read conn secret: %w", err)
	}
	user, cur := string(conn.Data[userKey]), string(conn.Data[passKey])
	if user == "" || cur == "" {
		stop(ctx)
		return nil, fmt.Errorf("%w: conn secret lacks %s/%s", ErrInvalid, userKey, passKey)
	}
	superseded := cur != newPw && cur != oldPw
	if superseded {
		newPw = cur
	}
	legacyRoot, err := s.setDBPassword(ctx, ns, a, user, newPw, oldPw, ch.get(credKeyNew))
	if err == nil && repair && a.Spec.Kind == "postgres" && a.Spec.AppRole {
		// Backups and PITR sign in as the superuser over TCP.
		if apw := string(s.secretValue(ctx, ns, a.Name+adminSecretSuffix, "ADMIN_PASSWORD")); apw != "" {
			err = s.alterPostgresPassword(ctx, ns, a.Name, "postgres", apw)
		}
	}
	switch {
	case err == nil:
	case repair:
		stop(ctx)
		return nil, err
	default:
		var exit exec.CodeExitError
		if errors.As(err, &exit) && !ch.resumed && cur == oldPw {
			// The command ran and reported failure. Setting the password the
			// Secret holds settles which one the database has.
			if _, rerr := s.setDBPassword(ctx, ns, a, user, oldPw, newPw); rerr == nil {
				ch.finish(ctx)
				return nil, fmt.Errorf("%w (the password is unchanged)", err)
			}
		}
		stop(ctx)
		return nil, fmt.Errorf("%w: %w; whether the database took the new password is unknown. It is recorded and kuso retries every minute; repair-password retries now", ErrConflict, err)
	}
	if !superseded && !repair {
		err = s.updateConnSecret(ctx, ns, connName, func(sec *corev1.Secret) (bool, error) {
			switch string(sec.Data[passKey]) {
			case newPw:
				return false, nil
			case oldPw:
			default:
				return false, fmt.Errorf("%w: %s changed while its password was rotated", ErrConflict, connName)
			}
			data, err := rotatedConnData(a.Spec.Kind, sec.Data, newPw)
			if err != nil {
				return false, err
			}
			sec.Data = data
			return true, nil
		})
		if err != nil {
			stop(ctx)
			return nil, fmt.Errorf("%w: the database has the new password but writing %s failed: %w; kuso retries every minute, repair-password retries now", ErrConflict, connName, err)
		}
	}
	switch {
	case repair:
		if ch.get(credKeyPending) != "" {
			s.restartPooler(ctx, ns, a.Name)
			s.restartConnConsumers(ctx, ns, connName)
		}
		ch.finish(ctx)
		return nil, nil
	case superseded:
		ch.finish(ctx)
		return nil, fmt.Errorf("%w: %s was rewritten while a rotation was unfinished; the database now has the password it holds. Rotate again", ErrConflict, connName)
	}
	s.restartPooler(ctx, ns, a.Name)
	s.restartConnConsumers(ctx, ns, connName)
	ch.finish(ctx)
	// The helm release is where a lost Secret is put back from.
	if err := s.nudgeAddon(ctx, ns, a.Name); err != nil {
		slog.WarnContext(ctx, "addons: the release still holds the previous password until its next reconcile", "addon", a.Name, "err", err)
	}
	res := &DBRotateResult{User: user, RootRotated: legacyRoot}
	res.Message = fmt.Sprintf("%s has a new password in %s; services using it are restarting. Sessions opened with the old password stay connected until they close. A kuso sandbox already running still has the old password: create a new one (kuso sandbox create).", user, connName)
	if legacyRoot {
		res.Message += " This addon predates separate root credentials, so root moved to the new password too."
	}
	return res, nil
}

// setDBPassword makes the database expect pw for the app user. auth lists
// the passwords it may expect now; mysql has no other way in.
func (s *Service) setDBPassword(ctx context.Context, ns string, a *kube.KusoAddon, user, pw string, auth ...string) (legacyRoot bool, err error) {
	switch a.Spec.Kind {
	case "postgres":
		return false, s.alterPostgresPassword(ctx, ns, a.Name, user, pw)
	case "rabbitmq":
		// Without the argument it reads the password from stdin.
		_, stderr, err := s.execInPodStdin(ctx, ns, a.Name+"-0", "rabbitmq", []string{"rabbitmqctl", "change_password", user}, pw+"\n")
		if err != nil {
			return false, fmt.Errorf("set rabbitmq password: %w: %s", err, redactSecret(stderr, pw))
		}
		return false, nil
	}
	// A mysql addon from before appRole has no admin Secret: its root shares
	// the app password, so a leaked DSN is a root credential. Root moves with
	// the app user there; otherwise the old password would stay a way in.
	admin, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, a.Name+adminSecretSuffix, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("read admin secret: %w", err)
	}
	legacyRoot = err != nil
	var logins []mysqlLogin
	for _, p := range append(auth, pw) {
		l := mysqlLogin{user, p}
		if legacyRoot {
			l.user = "root"
		}
		if p != "" && !slices.Contains(logins, l) {
			logins = append(logins, l)
		}
	}
	if !legacyRoot {
		logins = append(logins, mysqlLogin{"root", string(admin.Data["ADMIN_PASSWORD"])})
	}
	return legacyRoot, s.alterMySQLPassword(ctx, ns, a.Name, user, pw, legacyRoot, logins)
}

// alterPostgresPassword runs ALTER ROLE inside the addon pod over the local
// trust socket, as the pod's superuser (postgresExecTarget), so it works
// whatever password the server currently expects.
func (s *Service) alterPostgresPassword(ctx context.Context, ns, fqn, user, pw string) error {
	pod, psqlUser, err := s.postgresExecTarget(ctx, ns, fqn, user)
	if err != nil {
		return err
	}
	var secrets []string
	psql := func(stmt string) (string, error) {
		args := []string{"env", pinnedSearchPath, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-tAq", "-U", psqlUser, "-d", "postgres", "-f", "-"}
		out, stderr, err := s.execInPodStdin(ctx, ns, pod, "postgres", append(slices.Clone(args), "-h", "/var/run/postgresql"), stmt)
		if err == nil {
			return strings.TrimSpace(out), nil
		}
		// Some images set PGHOST differently.
		out, stderr2, err := s.execInPodStdin(ctx, ns, pod, "postgres", args, stmt)
		if err != nil {
			return "", fmt.Errorf("set postgres password: %w: %s (fallback: %s)", err, redactSecret(stderr, secrets...), redactSecret(stderr2, secrets...))
		}
		return strings.TrimSpace(out), nil
	}
	// A role stored as md5 stays md5: its clients, or pg_hba.conf, may not
	// do SCRAM.
	stored, err := psql(`SELECT coalesce((SELECT CASE WHEN rolpassword LIKE 'md5%' THEN 'md5' WHEN rolpassword LIKE 'SCRAM%' THEN 'scram' END FROM pg_authid WHERE rolname = ` + pq.QuoteLiteral(user) + `), current_setting('password_encryption'))`)
	if err != nil {
		return err
	}
	lit := pgPasswordLiteral(pw)
	if stored == "md5" {
		sum := md5.Sum([]byte(pw + user))
		lit = "'md5" + hex.EncodeToString(sum[:]) + "'"
	}
	secrets = []string{pw, lit, strings.Trim(lit, "'")}
	_, err = psql(fmt.Sprintf(`ALTER ROLE %s WITH PASSWORD %s`, pq.QuoteIdentifier(user), lit))
	return err
}

type mysqlLogin struct{ user, pw string }

// alterMySQLPassword sets the app user's password, trying each login until
// the server accepts one (an account may change its own password, so the app
// user will do). withRoot also moves root, for addons whose root shares it.
func (s *Service) alterMySQLPassword(ctx context.Context, ns, fqn, user, pw string, withRoot bool, logins []mysqlLogin) error {
	lit := func(v string) string {
		return "'" + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), "'", `\'`) + "'"
	}
	secrets := []string{pw}
	for _, l := range logins {
		secrets = append(secrets, l.pw)
	}
	err := fmt.Errorf("%w: no password to sign in with", ErrInvalid)
	for _, l := range logins {
		stmt := fmt.Sprintf("ALTER USER %s@'%%' IDENTIFIED BY %s", lit(user), lit(pw))
		switch {
		case withRoot:
			stmt += fmt.Sprintf("; ALTER USER IF EXISTS 'root'@'%%' IDENTIFIED BY %[1]s; ALTER USER IF EXISTS 'root'@'localhost' IDENTIFIED BY %[1]s", lit(pw))
		case l.user == user:
			stmt = "ALTER USER CURRENT_USER() IDENTIFIED BY " + lit(pw)
		}
		// The first line of stdin is the login's password, the rest is SQL.
		_, stderr, xerr := s.execInPodStdin(ctx, ns, fqn+"-0", "mysql", []string{
			"sh", "-c", `IFS= read -r MYSQL_PWD; export MYSQL_PWD; exec mysql -h 127.0.0.1 -u "$1"`, "sh", l.user,
		}, l.pw+"\n"+stmt)
		if xerr == nil {
			return nil
		}
		err = fmt.Errorf("set mysql password: %w: %s", xerr, redactSecret(stderr, secrets...))
		if !strings.Contains(stderr, "ERROR 1045") {
			return err
		}
	}
	return err
}

// restartPooler rolls the PgBouncer Deployment, whose userlist is rendered
// from the conn Secret at pod start. Absent pooler is fine.
func (s *Service) restartPooler(ctx context.Context, ns, fqn string) {
	patch := fmt.Appendf(nil, `{"spec":{"template":{"metadata":{"annotations":{"kuso.sislelabs.com/restartedAt":%q}}}}}`, time.Now().UTC().Format(time.RFC3339))
	_, err := s.Kube.Clientset.AppsV1().Deployments(ns).Patch(ctx, fqn+"-pooler", types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		slog.Default().Warn("addons: restart pooler after password rotation", "addon", fqn, "err", err)
	}
}
