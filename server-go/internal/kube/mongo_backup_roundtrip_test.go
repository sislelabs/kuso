package kube

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/testsh"
)

// The MongoDB backup CronJob and restore script, run in the backup image
// built from this tree against a real mongo (the default version): in place,
// into an addon whose database has another name, and with a damaged dump.
func TestMongoBackupRestore_Docker(t *testing.T) {
	docker := requireDocker(t)
	image := testsh.BackupImage(t, docker)
	const mongoImage = "mongo:8"
	ensureImage(t, docker, mongoImage)
	script := renderedCronJobScript(t, "mongodb")

	id := fmt.Sprintf("kuso-mongort-%d", time.Now().UnixNano())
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
	js("neighbour", `db.keep.insertOne({_id:1})`)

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
	keyOut, err := inImage(`cd /store/backups && ls alpha/alpha-mongo/*.archive.gz`)
	if err != nil {
		t.Fatalf("find dump: %v\n%s", err, keyOut)
	}
	dump := "KEY=" + strings.TrimSpace(keyOut)
	p, _ := backup.NewDefaultRegistry().For("mongodb")
	const state = `JSON.stringify([db.users.find().sort({_id:1}).toArray().map(d => d._id + d.v), db.users.getIndexes().some(i => i.name == "v_unique" && i.unique), db.orders.countDocuments(), db["dotted.name"].countDocuments()])`
	const want = `[["1one","2two","3three"],true,1,1]`

	// Damaged while the app was live: changed, deleted, dropped, indexes gone.
	js("app", `db.users.updateOne({_id:1},{$set:{v:"oops"}}); db.users.deleteOne({_id:2}); db.users.insertOne({_id:9,v:"new"}); db.users.dropIndex("v_unique"); db.orders.drop(); db["dotted.name"].drop(); db.later.insertOne({_id:1})`)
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
	if got := js("neighbour", `db.keep.countDocuments()`); got != "1" {
		t.Error("another database was touched")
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

	if out, err := inImage(`head -c 200 "/store/backups/${KEY}" > /tmp/short && mv /tmp/short "/store/backups/${KEY}"
`+p.RestoreScript(), url("app"), dump); err == nil {
		t.Errorf("a damaged dump was restored:\n%s", out)
	}
	if got := js("app", `db.users.countDocuments()`); got != "4" {
		t.Errorf("a refused restore changed the database: %s documents", got)
	}
}
