package compose

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const filesCompose = `
services:
  web:
    image: nginx:1.29
    configs:
      - source: site
        target: /etc/nginx/conf.d/site.conf
        mode: 0440
      - inline
      - source: cloud
        target: /etc/cloud.conf
      - source: tls
        target: /etc/nginx/tls.key
      - source: hosts
        target: /etc/hosts
    secrets:
      - db_password
      - source: api-token
        target: token
    volumes:
      - ./nginx.conf:/etc/nginx/nginx.conf:ro
      - ./prometheus.yml:/etc/prometheus/prometheus.yml
      - ./conf.d:/etc/extra
      - ./missing.conf:/etc/missing.conf
      - ./big.bin:/etc/big.bin
      - ./gcp-service-account.json:/etc/gcp/sa.json
      - /var/run/docker.sock:/var/run/docker.sock
      - data:/data
configs:
  site: { file: ./site.conf }
  inline: { content: "a=$${b}" }
  cloud: { external: true }
  tls: { file: ./server.key }
  hosts: { content: x }
secrets:
  db_password: { file: ./db_password.txt }
  api-token: { environment: TOKEN }
volumes: { data: {} }
`

func TestConvertFiles(t *testing.T) {
	proj, err := Parse(context.Background(), []byte(filesCompose), "")
	if err != nil {
		t.Fatal(err)
	}
	read := []string{}
	doc, rep := ConvertWith(proj, "shop", Options{ReadFile: func(name string) (string, error) {
		read = append(read, name)
		switch strings.TrimPrefix(name, "./") {
		case "site.conf":
			return "server {}", nil
		case "nginx.conf":
			return "events {}", nil
		case "prometheus.yml":
			return "global: {}", nil
		case "conf.d":
			return "", ErrNotAFile
		case "big.bin":
			return "\xff\x00", nil
		}
		return "", errors.New("not found")
	}})
	want := []File{
		{Path: "/etc/gcp/sa.json", SecretKey: "GCP_SERVICE_ACCOUNT_JSON"},
		{Path: "/etc/nginx/conf.d/site.conf", Content: "server {}", Mode: "0440"},
		{Path: "/etc/nginx/nginx.conf", Content: "events {}"},
		{Path: "/etc/nginx/tls.key", SecretKey: "TLS"},
		{Path: "/etc/prometheus/prometheus.yml", Content: "global: {}"},
		{Path: "/inline", Content: "a=${b}"},
		{Path: "/run/secrets/db_password", SecretKey: "DB_PASSWORD"},
		{Path: "/run/secrets/token", SecretKey: "API_TOKEN"},
	}
	if got := doc.Services[0].Files; !reflect.DeepEqual(got, want) {
		t.Errorf("files\n got %+v\nwant %+v", got, want)
	}
	for _, name := range read {
		if strings.Contains(name, "password") || strings.Contains(name, "server.key") || strings.Contains(name, "service-account") {
			t.Errorf("read %s, whose contents must not reach kuso.yaml", name)
		}
	}
	notes := ""
	for _, n := range rep.Notes {
		notes += string(n.Action) + " " + n.Detail + "\n"
	}
	for _, what := range []string{`config "cloud"`, `can't mount a file at "/etc/hosts"`, "is a directory", "missing.conf", "not text", "docker.sock", "read-only", "kuso secret set"} {
		if !strings.Contains(notes, what) {
			t.Errorf("report doesn't mention %q:\n%s", what, notes)
		}
	}
	if len(doc.Services[0].Volumes) != 1 {
		t.Errorf("volumes %+v", doc.Services[0].Volumes)
	}
}

// An uploaded compose file has no files next to it.
func TestConvertFiles_Upload(t *testing.T) {
	proj, err := ParseUploaded(context.Background(), []byte(filesCompose))
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := Convert(proj, "shop")
	for _, f := range doc.Services[0].Files {
		if f.Content != "" && f.Path != "/inline" {
			t.Errorf("read a file on the server: %+v", f)
		}
	}
}
