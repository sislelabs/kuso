package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
	"github.com/sislelabs/kuso/mcp/internal/tools"
)

const maxHTTPBody = 4 << 20

type tokenKey struct{}

// httpHandler serves MCP over streamable HTTP at /mcp. Each request acts
// with the kuso token in its own Authorization header, never with a token
// of this process, so the caller gets exactly the permissions, scope and
// audit trail that token has. It is stateless: no session outlives a
// request, so there is none to steal and any replica can answer.
func httpHandler(kusoURL string, readOnly bool) http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		token, _ := r.Context().Value(tokenKey{}).(string)
		return newServer(&config.Config{URL: kusoURL, Token: token, ReadOnly: readOnly, Stateless: true})
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r)
		if !ok {
			unauthorized(w, "send a kuso API token: Authorization: Bearer <token>")
			return
		}
		if err := checkToken(r.Context(), kusoURL, token); err != nil {
			var ae *kusoclient.APIError
			if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
				unauthorized(w, "kuso refused this token")
				return
			}
			log.Printf("kuso-mcp: check token: %v", err)
			http.Error(w, "the kuso server could not be reached", http.StatusBadGateway)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHTTPBody)
		streamable.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenKey{}, token)))
	})
	return mux
}

func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

func unauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="kuso"`)
	http.Error(w, msg, http.StatusUnauthorized)
}

// checkToken asks kuso whether the token is valid, so an invalid one is
// refused at the door instead of listing tools that can only fail.
func checkToken(ctx context.Context, kusoURL, token string) error {
	return kusoclient.New(&config.Config{URL: kusoURL, Token: token}).GetJSON(ctx, "/api/auth/session", nil)
}

func newServer(cfg *config.Config) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: buildVersion()}, &mcp.ServerOptions{Instructions: tools.Instructions})
	tools.Register(server, cfg)
	return server
}

func serveHTTP(addr, kusoURL string, readOnly bool) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           httpHandler(kusoURL, readOnly),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Printf("kuso-mcp: serving MCP at http://%s/mcp for %s", addr, kusoURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
