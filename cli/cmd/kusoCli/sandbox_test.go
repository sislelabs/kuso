package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kuso/pkg/kusoApi"
)

// cp sends a file as base64 stdin of a write in the sandbox, and reads one
// back with cat; the bytes survive both ways and a failed command fails
// the copy with its exit code.
func TestSandboxCp(t *testing.T) {
	stored := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/p1/sandboxes/sb1/exec" || r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var req kusoApi.SandboxExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Base64 {
			t.Errorf("request %+v %v", req, err)
		}
		res := kusoApi.SandboxExecResult{Base64: true, ExitCode: new(int)}
		switch req.Command[0] {
		case "sh":
			data, _ := base64.StdEncoding.DecodeString(req.Stdin)
			stored[req.Command[len(req.Command)-1]] = data
		case "cat":
			data, ok := stored[req.Command[len(req.Command)-1]]
			if !ok {
				code := 1
				res.ExitCode = &code
				res.Stderr = base64.StdEncoding.EncodeToString([]byte("no such file"))
			}
			res.Stdout = base64.StdEncoding.EncodeToString(data)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api = nil })

	dir := t.TempDir()
	src := filepath.Join(dir, "in.bin")
	content := []byte{0, 1, 2, 255, '\n'}
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sandboxUpload("p1", "sb1", src, "data/in.bin"); err != nil {
		t.Fatal(err)
	}
	if string(stored["data/in.bin"]) != string(content) {
		t.Fatalf("stored %v", stored)
	}
	if err := sandboxDownload("p1", "sb1", "data/in.bin", dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "in.bin"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("downloaded %v %v", got, err)
	}
	err = sandboxDownload("p1", "sb1", "missing", filepath.Join(dir, "x"))
	if err == nil || exitCodeOf(err) != 1 {
		t.Errorf("missing file: %v", err)
	}
	if err := sandboxUpload("p1", "sb1", dir, "d"); err == nil {
		t.Error("uploaded a directory")
	}
}
