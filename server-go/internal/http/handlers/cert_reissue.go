package handlers

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
)

var certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

// ReissueCert is POST .../services/{service}/envs/{env}/domains/{host}/reissue.
// It deletes the TLS Secret of a certificate that is failing or about to
// expire, which makes cert-manager request a new one at once instead of
// waiting out its retry back-off. A healthy certificate is left alone:
// deleting it would only show visitors a warning for nothing.
func (h *ProjectsHandler) ReissueCert(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service, env := envGroupTarget(ctx, h.Kube, h.Namespace, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"))
	host := strings.ToLower(chi.URLParam(r, "host"))
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if h.Kube == nil || h.Kube.Dynamic == nil || h.Kube.Clientset == nil {
		writeErr(w, http.StatusServiceUnavailable, "no cluster connection")
		return
	}
	ns := projectNamespace(ctx, h.Kube, h.Namespace, project)
	e, err := h.Kube.ResolveServiceEnv(ctx, ns, project, service, env)
	if err != nil {
		h.fail(w, "reissue certificate", err)
		return
	}
	hosts := append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...)
	if !slices.ContainsFunc(hosts, func(x string) bool { return strings.EqualFold(x, host) }) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("domain %q is not on %s (%s)", host, service, env))
		return
	}
	certs, err := h.insightsCerts.list(ctx, h.Kube.Dynamic)
	if err != nil && !apierrors.IsNotFound(err) {
		h.fail(w, "reissue certificate", err)
		return
	}
	var cert *hostcheck.Cert
	for i := range certs {
		c := &certs[i]
		if c.Namespace == e.Namespace && slices.ContainsFunc(c.DNSNames, func(x string) bool { return strings.EqualFold(x, host) }) {
			cert = c
			break
		}
	}
	if cert == nil {
		writeErr(w, http.StatusNotFound, "no certificate is being requested for "+host+"; check that the domain has TLS on")
		return
	}
	if _, bad := hostcheck.CertProblem(*cert, time.Now(), certWarnDays); !bad {
		writeErr(w, http.StatusConflict, "the certificate for "+host+" is fine; nothing to reissue")
		return
	}
	obj, err := h.Kube.Dynamic.Resource(certificateGVR).Namespace(cert.Namespace).Get(ctx, cert.Name, metav1.GetOptions{})
	if err != nil {
		h.fail(w, "reissue certificate", err)
		return
	}
	secret, _, _ := unstructured.NestedString(obj.Object, "spec", "secretName")
	if secret == "" {
		writeErr(w, http.StatusConflict, "the certificate names no secret")
		return
	}
	err = h.Kube.Clientset.CoreV1().Secrets(cert.Namespace).Delete(ctx, secret, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		h.fail(w, "reissue certificate", err)
		return
	}
	if h.Audit != nil {
		service, env := kube.EnvShownAs(project, e)
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "warn", Action: "certificate.reissue", Pipeline: project, App: service, Phase: env,
			Resource: "certificate", Message: fmt.Sprintf("reissue %s (%s): deleted %s/%s", host, env, cert.Namespace, secret),
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "requested", "host": host, "certificate": cert.Name})
}
