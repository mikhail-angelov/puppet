package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	registrationPath = "/_puppet/register"
	registrationTTL  = 24 * time.Hour
)

var validPrefix = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type server struct {
	dataDir   string
	tokenHash [sha256.Size]byte
	transport *http.Transport
}

func main() {
	addr := flag.String("listen", ":8080", "HTTP listen address")
	dataDir := flag.String("data-dir", "/data", "directory for registrations")
	tunnelsDir := flag.String("tunnels-dir", "/tunnels", "directory for SSH sockets")
	flag.Parse()

	token := os.Getenv("PUPPET_TOKEN")
	if token == "" {
		log.Fatal("PUPPET_TOKEN is required")
	}
	if err := os.MkdirAll(*dataDir, 0700); err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           newServer(*dataDir, *tunnelsDir, token),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("listening on %s", *addr)
	log.Fatal(httpServer.ListenAndServe())
}

func newServer(dataDir, tunnelsDir, token string) *server {
	dialer := net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			name, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, "unix", filepath.Join(tunnelsDir, name+".sock"))
		},
	}
	return &server{
		dataDir:   dataDir,
		tokenHash: sha256.Sum256([]byte(token)),
		transport: transport,
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == registrationPath {
		s.register(w, r)
		return
	}

	now := time.Now()
	prefix, _, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	if validPrefix.MatchString(prefix) {
		if s.forwardIfActive(w, r, prefix, now) {
			return
		}
	}
	if !s.forwardIfActive(w, r, "", now) {
		http.NotFound(w, r)
	}
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := sha256.Sum256([]byte(token))
	if !ok || subtle.ConstantTimeCompare(hash[:], s.tokenHash[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "invalid registration key", http.StatusUnauthorized)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid registration form", http.StatusBadRequest)
		return
	}
	values := r.PostForm["prefix"]
	if len(values) != 1 || (values[0] != "" && !validPrefix.MatchString(values[0])) {
		http.Error(w, "prefix must be empty or contain 1–63 lowercase letters, digits or hyphens, starting with a letter or digit", http.StatusBadRequest)
		return
	}
	prefix := values[0]
	expiresAt := time.Now().UTC().Add(registrationTTL)
	if err := s.saveRegistration(prefix, expiresAt); err != nil {
		log.Printf("save registration for %q: %v", prefix, err)
		http.Error(w, "could not save registration", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Prefix    string    `json:"prefix"`
		ExpiresAt time.Time `json:"expiresAt"`
	}{Prefix: prefix, ExpiresAt: expiresAt})
}

func (s *server) saveRegistration(prefix string, expiresAt time.Time) error {
	file, err := os.CreateTemp(s.dataDir, ".registration-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(expiresAt.Format(time.RFC3339Nano))
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.dataDir, routeName(prefix)))
}

func (s *server) forwardIfActive(w http.ResponseWriter, r *http.Request, prefix string, now time.Time) bool {
	name := routeName(prefix)
	data, err := os.ReadFile(filepath.Join(s.dataDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		log.Printf("read registration for %q: %v", prefix, err)
		http.Error(w, "could not read registration", http.StatusInternalServerError)
		return true
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, string(data))
	if err != nil {
		log.Printf("read expiry for %q: %v", prefix, err)
		http.Error(w, "could not read registration", http.StatusInternalServerError)
		return true
	}
	if !now.Before(expiresAt) {
		return false
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiresAt)
	defer cancel()
	r = r.WithContext(ctx)

	target := url.URL{Scheme: "http", Host: name}
	proxy := &httputil.ReverseProxy{
		Transport: s.transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(&target)
			req.Out.Host = req.In.Host
			req.Out.Header["X-Forwarded-For"] = req.In.Header["X-Forwarded-For"]
			req.SetXForwarded()
			if req.In.Header.Get("X-Forwarded-Proto") == "https" {
				req.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("SSH tunnel for %q: %v", prefix, err)
			http.Error(w, "SSH tunnel is unavailable", http.StatusServiceUnavailable)
		},
	}
	if prefix == "" {
		proxy.ServeHTTP(w, r)
	} else {
		http.StripPrefix("/"+prefix, proxy).ServeHTTP(w, r)
	}
	return true
}

func routeName(prefix string) string {
	if prefix == "" {
		return "root"
	}
	return "route-" + prefix
}
