package reqlog

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

func TestParse(t *testing.T) {
	t.Parallel()
	r, ok := Parse(`{"ClientAddr":"1.2.3.4:5","DownstreamContentSize":19,"DownstreamStatus":502,"Duration":1500000,"RequestHost":"Shop.IO","RequestMethod":"get","RequestPath":"/a?token=s3cret","level":"info","request_Authorization":"Bearer x"}`)
	if !ok || r.Host != "shop.io" || r.Method != "GET" || r.Path != "/a" || r.Status != 502 || r.Duration != 1500*time.Microsecond || r.Bytes != 19 {
		t.Fatalf("got %+v %v", r, ok)
	}
	for _, line := range []string{
		"", "time=... level=info", `{"level":"error","msg":"x"}`, `{"DownstreamStatus":"x"}`,
		`{"DownstreamStatus":200}`, `{"DownstreamStatus":0,"RequestHost":"a"}`, `{"DownstreamStatus":200,"RequestHost":"a"`,
	} {
		if _, ok := Parse(line); ok {
			t.Errorf("%q parsed as a request", line)
		}
	}
	if r, _ := Parse(`{"DownstreamStatus":200,"RequestHost":"a","RequestMethod":"GE T\u0000","Duration":-5}`); r.Method != "OTHER" || r.Duration != 0 {
		t.Errorf("odd line = %+v", r)
	}
}

func TestSanitizePath(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/":                                  "/",
		"":                                   "/",
		"/users/42/posts":                    "/users/42/posts",
		"/a?x=1&token=abc#frag":              "/a",
		"/a%3Ftoken=abc":                     "/a",
		"/a%23b":                             "/a",
		"/a;jsessionid=ABC123/b":             "/a/b",
		"http://user:pw@shop.io/x?y":         "/x",
		"http://user:pw@shop.io":             "/",
		"/blog/my-first-post-from-2024-hi":   "/blog/my-first-post-from-2024-hi",
		"/_next/static/chunks/main-4f3a9.js": "/_next/static/chunks/main-4f3a9.js",
		"/o/3f2504e0-4f89-11d3-9a0c-0305e82c3301":       "/o/3f2504e0-4f89-11d3-9a0c-0305e82c3301",
		"/invite/3f2504e0-4f89-11d3-9a0c-0305e82c3301":  "/invite/:redacted",
		"/reset-password/Ab3dEf":                        "/reset-password/:redacted",
		"/reset/form":                                   "/reset/form",
		"/webhooks/sk_live_51H8abc":                     "/webhooks/:redacted",
		"/x/eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc-_": "/x/:redacted",
		"/x/9f86d081884c7d659a2feaa0c55ad015":           "/x/:redacted",
		"/u/jane@example.com/edit":                      "/u/:redacted/edit",
		"/u/jane%40example.com":                         "/u/:redacted",
		"/a\x00b\nc":                                    "/abc",
		"/bad%zz":                                       "/bad%zz",
	} {
		if _, got := SanitizePath(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
	if _, got := SanitizePath("/" + strings.Repeat("é", 600)); len(got) > maxPath {
		t.Errorf("path of %d bytes stored", len(got))
	}
	// Routing needs the real path: masking must not move a request to
	// another service.
	if route, stored := SanitizePath("/9f86d081884c7d659a2feaa0c55ad015/x"); route != "/9f86d081884c7d659a2feaa0c55ad015/x" || stored == route {
		t.Errorf("route %q stored %q", route, stored)
	}
}

func TestClassifyAndRoom(t *testing.T) {
	t.Parallel()
	c := Config{Slow: time.Second, MaxPerMin: 100}
	for _, tc := range []struct {
		status int
		d      time.Duration
		want   Class
	}{
		{200, 0, ClassSuccess}, {304, 0, ClassSuccess}, {404, 0, ClassClientError}, {500, 0, ClassImportant},
		{200, 2 * time.Second, ClassImportant}, {404, 2 * time.Second, ClassImportant}, {101, time.Hour, ClassSuccess},
	} {
		if got := c.Classify(Request{Status: tc.status, Duration: tc.d}); got != tc.want {
			t.Errorf("%d %s → %d, want %d", tc.status, tc.d, got, tc.want)
		}
	}
	if !(c.Room(ClassSuccess) < c.Room(ClassClientError) && c.Room(ClassClientError) < c.Room(ClassImportant)) {
		t.Error("a 5xx must have room left when successes and 4xx have used theirs")
	}
}

func TestPodState(t *testing.T) {
	t.Parallel()
	pod := func(args ...string) *corev1.Pod {
		return &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Args: args}}}}
	}
	for _, tc := range []struct {
		args []string
		want State
	}{
		{nil, State{Found: true}},
		{[]string{"--accesslog=true"}, State{Found: true}},
		{[]string{"--accesslog=false", "--accesslog.format=json"}, State{Found: true}},
		{[]string{"--accessLog", "--accessLog.format=json"}, State{Found: true, Enabled: true}},
		{[]string{"--accesslog=true", "--accesslog.format=json", "--accesslog.filters.statuscodes=400-599"}, State{Found: true, Enabled: true, ErrorsOnly: true}},
		{[]string{"--accesslog=true", "--accesslog.format=json", "--accesslog.filepath=/x"}, State{Found: true}},
	} {
		if got := PodState(pod(tc.args...)); got != tc.want {
			t.Errorf("%v → %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

func TestLoadConfigOff(t *testing.T) {
	t.Setenv("KUSO_REQUEST_LOG", "off")
	if LoadConfig().Enabled {
		t.Error("KUSO_REQUEST_LOG=off must stop collection")
	}
	t.Setenv("KUSO_REQUEST_LOG", "")
	if c := LoadConfig(); !c.Enabled || c.SampleEvery != 10 || c.MaxPerMin != 600 {
		t.Errorf("defaults = %+v", c)
	}
}
