// forgejo-pages — a minimal, zero-config Pages server for Forgejo.
//
// Serves static files from a `pages/` directory in any repo, with no per-repo
// config. Just create a `pages/` dir in a repo's default branch and it's served
// at:
//
//	https://pages.example.com/<owner>/<repo>/...
//
// It reads directly from the bare git repos on disk (the same storage Forgejo
// uses), so there's no sync step. The `pages/` dir is read from the repo's
// default branch (HEAD).
//
// URL scheme (mirrors GitHub Pages project pages):
//	/owner/repo/            -> pages/index.html
//	/owner/repo/foo.html     -> pages/foo.html
//	/owner/repo/sub/         -> pages/sub/index.html
//	/owner/repo/sub          -> pages/sub/index.html (bare dir -> index)
//	/owner/                  -> pages/index.html from <owner>.forgejo (user page)
//
// Configuration: env vars (FORGEJO_PAGES_*) or a TOML config file (--config).
// Env vars take precedence over the config file.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	RepoRoot       string        // where Forgejo stores bare repos
	PagesDir       string        // directory inside each repo that is served
	Listen         string        // bind address/port
	CacheTTL       time.Duration // how long to cache a resolved file (0 disables)
	UserRepoSuffix string        // repo name suffix for user/org pages
}

func defaultConfig() Config {
	return Config{
		RepoRoot:       "/var/lib/forgejo/data/forgejo-repositories",
		PagesDir:       "pages",
		Listen:         "127.0.0.1:8088",
		CacheTTL:       30 * time.Second,
		UserRepoSuffix: ".forgejo",
	}
}

// loadConfig merges defaults, then a config file (if any), then env vars.
func loadConfig() (Config, error) {
	cfg := defaultConfig()

	// 1. Config file via --config or FORGEJO_PAGES_CONFIG.
	configPath := flag.String("config", "", "path to a TOML config file")
	flag.Parse()
	if *configPath == "" {
		*configPath = os.Getenv("FORGEJO_PAGES_CONFIG")
	}
	if *configPath != "" {
		if err := applyConfigFile(&cfg, *configPath); err != nil {
			return cfg, err
		}
	}

	// 2. Env vars override.
	applyEnv(&cfg)
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("FORGEJO_PAGES_REPO_ROOT"); v != "" {
		cfg.RepoRoot = v
	}
	if v := os.Getenv("FORGEJO_PAGES_DIR"); v != "" {
		cfg.PagesDir = v
	}
	if v := os.Getenv("FORGEJO_PAGES_LISTEN"); v != "" {
		cfg.Listen = v
	}
	if v := os.Getenv("FORGEJO_PAGES_CACHE_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.CacheTTL = d
		}
	}
	if v := os.Getenv("FORGEJO_PAGES_USER_REPO_SUFFIX"); v != "" {
		cfg.UserRepoSuffix = v
	}
}

// applyConfigFile reads a TOML config file. We parse only the keys we know and
// ignore unknown ones, so the file can be a superset.
func applyConfigFile(cfg *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %s: %w", path, err)
	}
	// Minimal TOML subset parser for our flat keys.
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		switch key {
		case "repo_root":
			cfg.RepoRoot = val
		case "pages_dir":
			cfg.PagesDir = val
		case "listen":
			cfg.Listen = val
		case "cache_ttl":
			if d, err := time.ParseDuration(val); err == nil {
				cfg.CacheTTL = d
			}
		case "user_repo_suffix":
			cfg.UserRepoSuffix = val
		}
	}
	return nil
}

var mimeTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".xml":   "application/xml; charset=utf-8",
	".txt":   "text/plain; charset=utf-8",
	".md":    "text/markdown; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".pdf":   "application/pdf",
	".wasm":  "application/wasm",
}

func contentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := mimeTypes[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

// isTree reports whether git show output is a tree listing (starts with "tree ").
func isTree(b []byte) bool {
	return len(b) >= 5 && string(b[:5]) == "tree "
}

// gitShow returns the content of <ref>:<path> in a bare repo, or an error.
func gitShow(ctx context.Context, repoDir, ref, filePath string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "show", ref+":"+filePath)
	cmd.Dir = repoDir
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// defaultBranch returns the repo's HEAD branch (e.g. "main" or "master").
func defaultBranch(ctx context.Context, repoDir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "symbolic-ref", "--short", "HEAD")
	cmd.Dir = repoDir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// cacheEntry caches a resolved file (or a negative result).
type cacheEntry struct {
	data     []byte
	served   string
	notFound bool
	expires  time.Time
}

// Server holds the config and a small cache.
type Server struct {
	cfg   Config
	mu    sync.Mutex
	cache map[string]cacheEntry
}

func NewServer(cfg Config) *Server {
	return &Server{cfg: cfg, cache: map[string]cacheEntry{}}
}

// resolve serves a single repo path. Returns data, servedName, or nil for 404.
// Results are cached for cfg.CacheTTL (0 disables caching).
func (s *Server) resolve(ctx context.Context, owner, repo, rest string) ([]byte, string) {
	cacheKey := owner + "/" + repo + "/" + rest
	if s.cfg.CacheTTL > 0 {
		s.mu.Lock()
		if e, ok := s.cache[cacheKey]; ok && time.Now().Before(e.expires) {
			s.mu.Unlock()
			if e.notFound {
				return nil, ""
			}
			return e.data, e.served
		}
		s.mu.Unlock()
	}

	repoDir := path.Join(s.cfg.RepoRoot, owner, repo+".git")
	if _, err := os.Stat(repoDir); err != nil {
		s.cacheResult(cacheKey, nil, "", true)
		return nil, ""
	}

	branch, err := defaultBranch(ctx, repoDir)
	if err != nil {
		s.cacheResult(cacheKey, nil, "", true)
		return nil, ""
	}

	// Build candidate git paths to try.
	var candidates []string
	if rest == "" || rest == "/" {
		candidates = []string{s.cfg.PagesDir + "/index.html"}
	} else if strings.HasSuffix(rest, "/") {
		candidates = []string{s.cfg.PagesDir + "/" + strings.TrimSuffix(rest, "/") + "/index.html"}
	} else {
		candidates = []string{s.cfg.PagesDir + "/" + rest, s.cfg.PagesDir + "/" + rest + "/index.html"}
	}

	for _, cand := range candidates {
		b, err := gitShow(ctx, repoDir, branch, cand)
		if err == nil {
			if isTree(b) {
				continue
			}
			s.cacheResult(cacheKey, b, cand, false)
			return b, cand
		}
	}
	s.cacheResult(cacheKey, nil, "", true)
	return nil, ""
}

// cacheResult stores a resolved (or negative) result.
func (s *Server) cacheResult(key string, data []byte, served string, notFound bool) {
	if s.cfg.CacheTTL <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[key] = cacheEntry{
		data:     data,
		served:   served,
		notFound: notFound,
		expires:  time.Now().Add(s.cfg.CacheTTL),
	}
}

func (s *Server) handler(w http.ResponseWriter, r *http.Request) {
	// Path: /owner/repo/rest  OR  /owner/  (user page)
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 1 || parts[0] == "" {
		http.Error(w, "usage: /<owner>/<repo>/<path> or /<owner>/", http.StatusBadRequest)
		return
	}
	owner := parts[0]

	// Security: reject any path traversal.
	for _, p := range parts {
		if strings.Contains(p, "..") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	var data []byte
	var servedName string

	if len(parts) >= 2 && parts[1] != "" {
		// Project page: /owner/repo/rest
		repo := parts[1]
		rest := strings.Join(parts[2:], "/")
		data, servedName = s.resolve(ctx, owner, repo, rest)
	} else {
		// User/org page: /owner/ -> <owner>.forgejo repo
		userRepo := owner + s.cfg.UserRepoSuffix
		data, servedName = s.resolve(ctx, owner, userRepo, "")
	}

	if data == nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType(servedName))
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(data)
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	srv := NewServer(cfg)
	log.Printf("forgejo-pages: root=%s pages=%s listen=%s cache_ttl=%s user_suffix=%s",
		cfg.RepoRoot, cfg.PagesDir, cfg.Listen, cfg.CacheTTL, cfg.UserRepoSuffix)
	http.HandleFunc("/", srv.handler)
	if err := http.ListenAndServe(cfg.Listen, nil); err != nil {
		log.Fatal(err)
	}
}
