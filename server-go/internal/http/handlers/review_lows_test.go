package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// S-4 / ISO-05: the marker is what gets a request past an environment's
// password, so no response may carry it, admin's included.
func TestWriteJSON_DropsBasicAuthMarker(t *testing.T) {
	t.Parallel()
	env := kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{BasicAuthSecret: "web-auth", BasicAuthMarker: "deadbeef", Branch: "main"}}
	for _, v := range []any{env, []kube.KusoEnvironment{env}} {
		rr := httptest.NewRecorder()
		writeJSON(rr, http.StatusOK, v)
		body := rr.Body.String()
		if strings.Contains(body, "deadbeef") || strings.Contains(body, "basicAuthMarker") {
			t.Errorf("marker in response: %s", body)
		}
		if !strings.Contains(body, `"basicAuthSecret":"web-auth"`) || !strings.Contains(body, `"branch":"main"`) {
			t.Errorf("neighbouring fields lost: %s", body)
		}
	}
}

// S-5: a tenant app on a subdomain can set kuso_oauth_state with
// Domain=<KUSO_DOMAIN>; over HTTPS only the __Host- cookie counts.
func TestOAuthStateCookieIsHostPrefixed(t *testing.T) {
	t.Parallel()
	req := func(proto, name string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/auth/github/callback?state=abc", nil)
		r.Header.Set("X-Forwarded-Proto", proto)
		r.AddCookie(&http.Cookie{Name: name, Value: "abc"})
		return r
	}
	if verifyStateCookie(req("https", "kuso_oauth_state")) {
		t.Error("a plantable state cookie was accepted over HTTPS")
	}
	if !verifyStateCookie(req("https", "__Host-kuso_oauth_state")) || !verifyStateCookie(req("http", "kuso_oauth_state")) {
		t.Error("the server's own state cookie was refused")
	}
	rr := httptest.NewRecorder()
	setStateCookie(rr, req("https", "x"), "abc")
	c := rr.Result().Cookies()[0]
	if c.Name != "__Host-kuso_oauth_state" || !c.Secure || c.Path != "/" || c.Domain != "" {
		t.Errorf("HTTPS state cookie = %+v", c)
	}
}

// S-6: revoking the token behind an open socket, or the role that allowed
// it, ends the socket; a permission blip does not.
func TestWatchWSAccess(t *testing.T) {
	shrinkKeepalive(t)
	run := func(t *testing.T, claims *auth.Claims, revoked func(jti string) bool, allowed func(n int) bool) bool {
		t.Helper()
		iss, err := auth.NewIssuer("test-secret", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		iss.SetRevocationChecker(func(_ context.Context, jti, _ string, _ time.Time) bool { return revoked(jti) })
		closed, returned := make(chan struct{}), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(returned)
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			n := 0
			watchWSAccess(ctx, cancel, conn, iss, claims, func(context.Context, *auth.Claims) bool { n++; return allowed(n) })
			select {
			case <-ctx.Done():
				close(closed)
			case <-time.After(500 * time.Millisecond):
			}
		}))
		defer srv.Close()
		c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _, _ = c.ReadMessage()
		<-returned
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}
	yes := func(int) bool { return true }
	ticket := &auth.Claims{UserID: "u1", ParentID: "parent"}
	if run(t, ticket, func(string) bool { return false }, yes) {
		t.Error("an allowed socket was closed")
	}
	if !run(t, ticket, func(jti string) bool { return jti == "parent" }, yes) {
		t.Error("socket survived its parent token's revocation")
	}
	if !run(t, ticket, func(string) bool { return false }, func(int) bool { return false }) {
		t.Error("socket survived losing the role")
	}
	if run(t, ticket, func(string) bool { return false }, func(n int) bool { return n%3 != 0 }) {
		t.Error("one failed permission read closed the socket")
	}
}

// A ticket minted from a token stops opening sockets when that token is
// revoked.
func TestWSTicketDiesWithItsParentToken(t *testing.T) {
	t.Parallel()
	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := iss.Sign(auth.Claims{UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := iss.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := iss.SignWSTicket(*parent, "/ws/x")
	if err != nil {
		t.Fatal(err)
	}
	iss.SetRevocationChecker(func(_ context.Context, jti, _ string, _ time.Time) bool { return jti == parent.ID })
	r := httptest.NewRequest(http.MethodGet, "/ws/x", nil)
	r.Header.Set("Sec-WebSocket-Protocol", "kuso.ticket, "+ticket)
	if _, _, ok := authenticateWS(httptest.NewRecorder(), r, iss); ok {
		t.Fatal("ticket outlived its parent token")
	}
}

// CON-12: resolving groups at the same time used to lose marks.
func TestResolveErrorGroups_Concurrent(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList"})
	for gvr, obj := range map[schema.GroupVersionResource]map[string]any{
		kube.GVRProjects: {"kind": "KusoProject", "metadata": map[string]any{"name": "p1", "namespace": "kuso"}},
		kube.GVRServices: {"kind": "KusoService", "metadata": map[string]any{"name": "p1-web", "namespace": "kuso",
			"labels": map[string]any{kube.LabelProject: "p1"}}, "spec": map[string]any{"project": "p1"}},
	} {
		obj["apiVersion"] = "application.kuso.sislelabs.com/v1alpha1"
		if _, err := dyn.Resource(gvr).Namespace("kuso").Create(context.Background(), &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	h := &ErrorsHandler{DB: d, Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso", Logger: quietLogger()}
	r := chi.NewRouter()
	r.Post("/api/projects/{project}/services/{service}/errors/{fingerprint}/resolve", h.Resolve)
	const n = 12
	events := make([]db.ErrorEvent, n)
	for i := range events {
		events[i] = db.ErrorEvent{Project: "p1", Service: "p1-web", Fingerprint: fmt.Sprintf("fp%d", i), Ts: time.Now()}
	}
	if err := d.RecordErrors(t.Context(), events, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rr := auditDo(t, r, auditAdmin, http.MethodPost, fmt.Sprintf("/api/projects/p1/services/web/errors/fp%d/resolve", i), ""); rr.Code != http.StatusOK {
				t.Errorf("resolve %d: %d %s", i, rr.Code, rr.Body.String())
			}
		}()
	}
	wg.Wait()
	marks, err := h.loadResolved(context.Background(), "p1", "p1-web")
	if err != nil || len(marks) != n {
		t.Fatalf("%d of %d marks kept (err %v)", len(marks), n, err)
	}
}
