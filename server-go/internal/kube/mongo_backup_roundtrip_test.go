package kube

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/testsh"
)

// The MongoDB backup CronJob and restore script, run in the backup image
// built from this tree against a real mongo (the default version and
// the one before it): in place,
// into an addon whose database has another name, and with a damaged dump. The
// conn user is root, so databases beside MONGO_DB, users and roles the app
// made are part of the addon's data.
func TestMongoBackupRestore_Docker(t *testing.T) {
	t.Parallel()
	for _, mongoImage := range []string{"mongo:7", "mongo:8"} {
		t.Run(strings.ReplaceAll(mongoImage, ":", "-"), func(t *testing.T) {
			t.Parallel()
			testMongoRoundTrip(t, mongoImage)
		})
	}
}

func testMongoRoundTrip(t *testing.T, mongoImage string) {
	docker := requireDocker(t)
	image := testsh.BackupImage(t, docker)
	ensureImage(t, docker, mongoImage)
	script := renderedCronJobScript(t, "mongodb")

	id := fmt.Sprintf("kuso-mongort-%d", rand.Int64())
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	if out, err := run("network", "create", id); err != nil {
		t.Fatalf("network: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-db")
		_, _ = run("volume", "rm", "-f", id+"-store")
		_, _ = run("network", "rm", id)
	})
	if out, err := run("run", "-d", "--name", id+"-db", "--network", id,
		"-e", "MONGO_INITDB_ROOT_USERNAME=kuso", "-e", "MONGO_INITDB_ROOT_PASSWORD=app-pw", mongoImage); err != nil {
		t.Fatalf("start mongo: %v\n%s", err, out)
	}
	js := func(db, expr string) string {
		t.Helper()
		out, err := run("exec", id+"-db", "mongosh", "--quiet", "mongodb://kuso:app-pw@127.0.0.1:27017/"+db+"?authSource=admin", "--eval", expr)
		if err != nil {
			t.Fatalf("mongosh %q: %v\n%s", expr, err, out)
		}
		return strings.TrimSpace(out)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		// The entrypoint's temporary server listens on localhost only; the
		// real one answers on the container's own name.
		if out, err := run("exec", id+"-db", "mongosh", "--quiet", "mongodb://kuso:app-pw@"+id+"-db:27017/admin", "--eval", "1"); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("mongo never came up: %s", out)
		}
		time.Sleep(2 * time.Second)
	}
	js("app", `db.users.insertMany([{_id:1,v:"one"},{_id:2,v:"two"},{_id:3,v:"three"}]); db.users.createIndex({v:1},{unique:true,name:"v_unique"}); db.orders.insertOne({_id:1}); db["dotted.name"].insertOne({_id:1})`)
	js("app", `db.createCollection("events",{timeseries:{timeField:"t",metaField:"m"}}); db.events.insertOne({t:new Date(),m:1}); db.createView("firsts","users",[{$match:{_id:1}}]); db.users.createIndex({at:1},{expireAfterSeconds:99,name:"ttl"}); db.createCollection("checked",{validator:{$jsonSchema:{required:["x"]}}}); db.checked.insertOne({x:1}); db.createRole({role:"reader",privileges:[],roles:["read"]}); db.createUser({user:"appuser",pwd:"u",roles:["reader"]})`)
	js("admin", `db.createUser({user:"reports",pwd:"r",roles:["readAnyDatabase"]}); db.appdata.insertOne({_id:1})`)
	js("shop", `db.orders.insertMany([{_id:1},{_id:2}])`)

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	url := func(db string) string {
		return "MONGO_URL=mongodb://kuso:app-pw@" + id + "-db:27017/" + db + "?authSource=admin"
	}
	inImage := func(sh string, extra ...string) (string, error) {
		args := []string{"run", "--rm", "--network", id, "-v", id + "-store:/store", "-u", "0"}
		for _, e := range append([]string{"BUCKET=backups", "S3_ENDPOINT=http://unused", "PROJECT=alpha", "ADDON=alpha-mongo", "RETENTION_DAYS=0", "BACKUP_ENCRYPTION_KEY=" + key}, extra...) {
			args = append(args, "-e", e)
		}
		return run(append(args, "--entrypoint", "sh", image, "-c", fakeS3Shell+sh)...)
	}
	if out, err := inImage(script, url("app")); err != nil {
		t.Fatalf("backup run: %v\n%s", err, out)
	}
	keyOut, err := inImage(`cd /store/backups && ls alpha/alpha-mongo/*Z.archive.gz`)
	if err != nil {
		t.Fatalf("find dump: %v\n%s", err, keyOut)
	}
	dump := "KEY=" + strings.TrimSpace(keyOut)
	p, _ := backup.NewDefaultRegistry().For("mongodb")
	const state = `JSON.stringify([db.users.find().sort({_id:1}).toArray().map(d => d._id + d.v), db.users.getIndexes().some(i => i.name == "v_unique" && i.unique), db.orders.countDocuments(), db["dotted.name"].countDocuments()])`
	const want = `[["1one","2two","3three"],true,1,1]`
	const extras = `JSON.stringify([db.events.countDocuments(), db.firsts.countDocuments(), db.users.getIndexes().some(i => i.name == "ttl" && i.expireAfterSeconds == 99), db.checked.countDocuments(), !!db.getCollectionInfos({name:"checked"})[0].options.validator, db.getCollectionInfos({name:"events"})[0].type])`
	const wantExtras = `[1,1,true,1,true,"timeseries"]`
	login := func(user, pwd, db string) error {
		_, err := run("exec", id+"-db", "mongosh", "--quiet", "mongodb://"+user+":"+pwd+"@127.0.0.1:27017/app?authSource="+db, "--eval", "db.users.countDocuments()")
		return err
	}

	// Damaged while the app was live: changed, deleted, dropped, indexes gone.
	js("app", `db.users.updateOne({_id:1},{$set:{v:"oops"}}); db.users.deleteOne({_id:2}); db.users.insertOne({_id:9,v:"new"}); db.users.dropIndex("v_unique"); db.orders.drop(); db["dotted.name"].drop(); db.later.insertOne({_id:1}); db.events.drop(); db.firsts.drop(); db.checked.drop(); db.dropUser("appuser"); db.dropRole("reader")`)
	js("shop", `db.dropDatabase()`)
	js("admin", `db.dropUser("reports"); db.appdata.drop(); db.createUser({user:"newer",pwd:"n",roles:["root"]})`)
	if out, err := inImage(p.RestoreScript(), url("app"), dump); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if got := js("app", state); got != want {
		t.Errorf("after restore = %s, want %s", got, want)
	}
	// Documented: a collection the dump doesn't hold stays.
	if got := js("app", `db.later.countDocuments()`); got != "1" {
		t.Errorf("a collection newer than the dump: %s documents", got)
	}
	if got := js("app", extras); got != wantExtras {
		t.Errorf("after restore = %s, want %s", got, wantExtras)
	}
	if got := js("shop", `db.orders.countDocuments()`) + js("admin", `db.appdata.countDocuments()`); got != "21" {
		t.Errorf("the databases beside MONGO_DB were not restored: %s", got)
	}
	for _, u := range [][3]string{{"appuser", "u", "app"}, {"reports", "r", "admin"}, {"newer", "n", "admin"}} {
		if err := login(u[0], u[1], u[2]); err != nil {
			t.Errorf("user %s can't log in after the restore: %v", u[0], err)
		}
	}

	// Into an addon whose database has another name. The source must not move.
	js("app", `db.users.insertOne({_id:10,v:"written since"})`)
	if out, err := inImage(p.RestoreScript(), url("other"), dump); err != nil {
		t.Fatalf("restore into another addon: %v\n%s", err, out)
	}
	if got := js("other", state); got != want {
		t.Errorf("restored into another database = %s, want %s", got, want)
	}
	if got := js("app", `db.users.countDocuments()`); got != "4" {
		t.Errorf("the source was written to: %s documents", got)
	}
	// The dump's own "shop" would collide with an addon whose database it is.
	js("shop", `db.orders.insertOne({_id:99})`)
	if out, err := inImage(p.RestoreScript(), url("shop"), dump, "RESTORE_STRIP_OWNERSHIP=1"); err == nil || !strings.Contains(out, "shop") {
		t.Errorf("a restore that would mix two databases: %v\n%s", err, out)
	}
	if got := js("shop", `db.orders.countDocuments()`); got != "3" {
		t.Errorf("the refused restore changed shop: %s documents", got)
	}
	// A dump from before whole-server dumps: one database, no name recorded.
	if out, err := inImage(`mongodump --uri "${MONGO_URL}" --archive --gzip > /tmp/d && mkdir -p /store/backups/alpha/alpha-mongo && cp /tmp/d /store/backups/alpha/alpha-mongo/old.archive.gz
export BACKUP_ENCRYPTION_KEY= ALLOW_UNVERIFIED=1 KEY=alpha/alpha-mongo/old.archive.gz MONGO_URL="${NEW_URL}"
`+p.RestoreScript(), url("app"), "NEW_"+strings.Replace(url("legacy"), "MONGO_", "", 1)); err != nil {
		t.Fatalf("restore a single-database dump: %v\n%s", err, out)
	}
	if got := js("legacy", `db.users.countDocuments()`); got != "4" {
		t.Errorf("single-database dump restored %s documents", got)
	}

	if out, err := inImage(`head -c 200 "/store/backups/${KEY}" > /tmp/short && mv /tmp/short "/store/backups/${KEY}"
`+p.RestoreScript(), url("app"), dump); err == nil {
		t.Errorf("a damaged dump was restored:\n%s", out)
	}
	if got := js("app", `db.users.countDocuments()`); got != "4" {
		t.Errorf("a refused restore changed the database: %s documents", got)
	}
}
