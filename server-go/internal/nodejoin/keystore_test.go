package nodejoin

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/db"
)

type keyTable map[string]db.SSHKey

func (m keyTable) CreateSSHKey(_ context.Context, k db.SSHKey) error { m[k.ID] = k; return nil }
func (m keyTable) DeleteSSHKey(_ context.Context, id string) error   { delete(m, id); return nil }

func (m keyTable) GetSSHKey(_ context.Context, id string) (*db.SSHKey, error) {
	k, ok := m[id]
	if !ok {
		return nil, db.ErrNotFound
	}
	return &k, nil
}

func (m keyTable) ListSSHKeys(context.Context) ([]db.SSHKey, error) {
	var out []db.SSHKey
	for _, k := range m {
		k.PrivateKey = ""
		out = append(out, k)
	}
	return out, nil
}

func TestKeyStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := keyTable{}
	cs := fake.NewSimpleClientset()
	s := KeyStore{DB: d, Client: cs, Namespace: "kuso"}
	private := func(id string) string {
		t.Helper()
		k, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		return k.PrivateKey
	}

	// A key from before the upgrade, or one an older replica wrote.
	if err := d.CreateSSHKey(ctx, db.SSHKey{ID: "old", Name: "old", PrivateKey: "pem-old"}); err != nil {
		t.Fatal(err)
	}
	if got := private("old"); got != "pem-old" {
		t.Errorf("before the copy: %q", got)
	}
	if err := s.Create(ctx, db.SSHKey{ID: "new", Name: "new", PrivateKey: "pem-new"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(ctx, "kuso-ssh-key-new", metav1.GetOptions{}); err != nil {
		t.Errorf("a new key has no Secret: %v", err)
	}
	for range 2 { // two replicas
		if err := s.CopyToSecrets(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// A server from before this release finds both in the column.
	for id, want := range map[string]string{"old": "pem-old", "new": "pem-new"} {
		if k, err := d.GetSSHKey(ctx, id); err != nil || k.PrivateKey != want {
			t.Errorf("%s after a rollback: %+v %v", id, k, err)
		}
	}
	// What the next release does.
	for id, k := range d {
		k.PrivateKey = ""
		d[id] = k
	}
	if err := s.CopyToSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	if o, n := private("old"), private("new"); o != "pem-old" || n != "pem-new" {
		t.Errorf("without the column: %q %q", o, n)
	}
	if err := s.Delete(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	secs, err := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	if err != nil || len(secs.Items) != 1 || secs.Items[0].Name != "kuso-ssh-key-new" {
		t.Errorf("Secrets after the delete: %d, %v", len(secs.Items), err)
	}
}
