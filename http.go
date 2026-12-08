package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type mcpHTTP struct {
	adapter       *adapter
	allowedOrigin string
	token         [32]byte
	active        chan struct{}
}

func newHTTP(adapter *adapter, token, origin string) (*mcpHTTP, error) {
	if len(token) < 32 || token != strings.TrimSpace(token) || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("HTTP mode requires LARK_MCP_HTTP_TOKEN (at least 32 non-whitespace characters)")
	}
	if origin != "" {
		u, e := url.Parse(origin)
		if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return nil, errors.New("LARK_MCP_ALLOWED_ORIGIN must be an exact HTTP(S) origin without a path")
		}
	}
	return &mcpHTTP{adapter, origin, sha256.Sum256([]byte(token)), make(chan struct{}, 1)}, nil
}
func (m *mcpHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if origin := r.Header.Get("Origin"); origin != "" {
		if origin != m.allowedOrigin {
			http.Error(w, "Origin not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || !m.authorized(auth[0]) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="lark-cli-mcp"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json" {
		http.Error(w, "Expected application/json", http.StatusUnsupportedMediaType)
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !protocolSupported(v) {
		http.Error(w, "Unsupported MCP protocol version", http.StatusBadRequest)
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Unable to read request", http.StatusBadRequest)
		}
		return
	}
	req, invalid := parseRequest(payload)
	if invalid != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(invalid)
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.Method == "tools/call" {
		select {
		case m.active <- struct{}{}:
			defer func() { <-m.active }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Another tool call is running", http.StatusTooManyRequests)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(m.adapter.reply(r.Context(), req))
}
func (m *mcpHTTP) authorized(header string) bool {
	scheme, value, ok := strings.Cut(header, " ")
	actual := sha256.Sum256([]byte(value))
	return ok && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(actual[:], m.token[:]) == 1
}
func runHTTP(a *adapter) error {
	m, e := newHTTP(a, os.Getenv("LARK_MCP_HTTP_TOKEN"), os.Getenv("LARK_MCP_ALLOWED_ORIGIN"))
	if e != nil {
		return e
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if p, e := strconv.Atoi(port); e != nil || p < 1 || p > 65535 {
		return errors.New("invalid PORT")
	}
	srv := &http.Server{Addr: net.JoinHostPort("", port), Handler: m, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 12 * time.Second, WriteTimeout: 55 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10}
	ln, e := net.Listen("tcp", srv.Addr)
	if e != nil {
		return e
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	log.Print("Streamable HTTP listening on ", ln.Addr(), " at /mcp")
	e = srv.Serve(ln)
	if errors.Is(e, http.ErrServerClosed) {
		<-finished
		return nil
	}
	return e
}
