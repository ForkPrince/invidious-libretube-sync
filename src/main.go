package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	InvidiousURL      string
	ListenAddr        string
	SecretKey         string
	DataFile          string
	BasePath          string
	AllowRegistration bool
	TokenTTLDays      int
	FetchChannelMeta  bool
	FetchVideoMeta    bool
	MetadataWorkers   int
}

type Server struct {
	cfg   Config
	inv   *InvidiousClient
	store *Store
	auth  *Auth
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func loadConfig() (Config, error) {
	cfg := Config{
		InvidiousURL:      strings.TrimRight(envOr("INVIDIOUS_URL", ""), "/"),
		ListenAddr:        envOr("LISTEN_ADDR", ""),
		SecretKey:         os.Getenv("SECRET_KEY"),
		DataFile:          envOr("DATA_FILE", filepath.Join("data", "data.json")),
		BasePath:          "/" + strings.Trim(envOr("BASE_PATH", ""), "/"),
		AllowRegistration: envBool("ALLOW_REGISTRATION", true),
		TokenTTLDays:      envInt("TOKEN_TTL_DAYS", 365),
		FetchChannelMeta:  envBool("FETCH_CHANNEL_METADATA", true),
		FetchVideoMeta:    envBool("FETCH_VIDEO_METADATA", true),
		MetadataWorkers:   envInt("METADATA_WORKERS", 8),
	}
	if cfg.BasePath == "/" {
		cfg.BasePath = ""
	}
	if cfg.ListenAddr == "" {
		if port := envOr("PORT", ""); port != "" {
			cfg.ListenAddr = ":" + port
		} else {
			cfg.ListenAddr = ":8080"
		}
	}
	if cfg.InvidiousURL == "" {
		return cfg, fmt.Errorf("INVIDIOUS_URL is required, e.g. INVIDIOUS_URL=https://invidious.example.com")
	}
	if !strings.HasPrefix(cfg.InvidiousURL, "http://") && !strings.HasPrefix(cfg.InvidiousURL, "https://") {
		return cfg, fmt.Errorf("INVIDIOUS_URL must start with http:// or https://")
	}
	if cfg.TokenTTLDays < 1 {
		cfg.TokenTTLDays = 365
	}
	if cfg.MetadataWorkers < 1 {
		cfg.MetadataWorkers = 1
	}
	if cfg.MetadataWorkers > 32 {
		cfg.MetadataWorkers = 32
	}
	if cfg.SecretKey == "" {
		secret, err := loadOrCreateSecret(filepath.Join(filepath.Dir(cfg.DataFile), "secret.key"))
		if err != nil {
			return cfg, err
		}
		cfg.SecretKey = secret
	}
	return cfg, nil
}

func loadOrCreateSecret(path string) (string, error) {
	if data, err := os.ReadFile(path); err == nil {
		if secret := strings.TrimSpace(string(data)); secret != "" {
			return secret, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	buf := make([]byte, 48)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	secret := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		return "", err
	}
	log.Printf("SECRET_KEY not set, generated one and stored it in %s", path)
	return secret, nil
}

func newServer(cfg Config) (*Server, error) {
	store, err := OpenStore(cfg.DataFile)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:   cfg,
		inv:   NewInvidiousClient(cfg.InvidiousURL),
		store: store,
		auth:  NewAuth(cfg.SecretKey, time.Duration(cfg.TokenTTLDays)*24*time.Hour),
	}, nil
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.health)
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /meta", s.meta)

	mux.HandleFunc("POST /v1/account/login", s.syncLogin)
	mux.HandleFunc("POST /v1/account/register", s.syncRegister)
	mux.Handle("DELETE /v1/account/delete", s.requireAuth(s.syncDeleteAccount))
	mux.Handle("PATCH /v1/account/password", s.requireAuth(s.syncChangePassword))

	mux.Handle("GET /v1/subscriptions/{$}", s.requireAuth(s.syncGetSubscriptions))
	mux.Handle("GET /v1/subscriptions", s.requireAuth(s.syncGetSubscriptions))
	mux.Handle("PUT /v1/subscriptions/{$}", s.requireAuth(s.syncSubscribe))
	mux.Handle("PUT /v1/subscriptions", s.requireAuth(s.syncSubscribe))
	mux.Handle("GET /v1/subscriptions/{channel_id}", s.requireAuth(s.syncGetSubscription))
	mux.Handle("DELETE /v1/subscriptions/{channel_id}", s.requireAuth(s.syncUnsubscribe))

	mux.Handle("GET /v1/subscriptions/groups/{$}", s.requireAuth(s.syncGetGroups))
	mux.Handle("GET /v1/subscriptions/groups", s.requireAuth(s.syncGetGroups))
	mux.Handle("POST /v1/subscriptions/groups/{$}", s.requireAuth(s.syncCreateGroup))
	mux.Handle("POST /v1/subscriptions/groups", s.requireAuth(s.syncCreateGroup))
	mux.Handle("GET /v1/subscriptions/groups/{group_id}", s.requireAuth(s.syncGetGroup))
	mux.Handle("PATCH /v1/subscriptions/groups/{group_id}", s.requireAuth(s.syncUpdateGroup))
	mux.Handle("DELETE /v1/subscriptions/groups/{group_id}", s.requireAuth(s.syncDeleteGroup))
	mux.Handle("PUT /v1/subscriptions/groups/{group_id}/channels/{channel_id}", s.requireAuth(s.syncAddToGroup))
	mux.Handle("DELETE /v1/subscriptions/groups/{group_id}/channels/{channel_id}", s.requireAuth(s.syncRemoveFromGroup))

	mux.Handle("GET /v1/playlists/{$}", s.requireAuth(s.syncGetPlaylists))
	mux.Handle("GET /v1/playlists", s.requireAuth(s.syncGetPlaylists))
	mux.Handle("POST /v1/playlists/{$}", s.requireAuth(s.syncCreatePlaylist))
	mux.Handle("POST /v1/playlists", s.requireAuth(s.syncCreatePlaylist))
	mux.Handle("GET /v1/playlists/{playlist_id}", s.requireAuth(s.syncGetPlaylist))
	mux.Handle("PATCH /v1/playlists/{playlist_id}", s.requireAuth(s.syncUpdatePlaylist))
	mux.Handle("DELETE /v1/playlists/{playlist_id}", s.requireAuth(s.syncDeletePlaylist))
	mux.Handle("POST /v1/playlists/{playlist_id}/videos", s.requireAuth(s.syncAddToPlaylist))
	mux.Handle("DELETE /v1/playlists/{playlist_id}/videos/{video_id}", s.requireAuth(s.syncRemoveFromPlaylist))

	mux.Handle("GET /v1/playlist_bookmarks/{$}", s.requireAuth(s.syncGetBookmarks))
	mux.Handle("GET /v1/playlist_bookmarks", s.requireAuth(s.syncGetBookmarks))
	mux.Handle("POST /v1/playlist_bookmarks/{$}", s.requireAuth(s.syncCreateBookmark))
	mux.Handle("POST /v1/playlist_bookmarks", s.requireAuth(s.syncCreateBookmark))
	mux.Handle("GET /v1/playlist_bookmarks/{playlist_id}", s.requireAuth(s.syncGetBookmark))
	mux.Handle("DELETE /v1/playlist_bookmarks/{playlist_id}", s.requireAuth(s.syncDeleteBookmark))

	mux.Handle("GET /v1/watch_history/{$}", s.requireAuth(s.syncGetWatchHistory))
	mux.Handle("GET /v1/watch_history", s.requireAuth(s.syncGetWatchHistory))
	mux.Handle("PUT /v1/watch_history/{$}", s.requireAuth(s.syncAddWatchHistory))
	mux.Handle("PUT /v1/watch_history", s.requireAuth(s.syncAddWatchHistory))
	mux.Handle("DELETE /v1/watch_history/{$}", s.requireAuth(s.syncClearWatchHistory))
	mux.Handle("DELETE /v1/watch_history", s.requireAuth(s.syncClearWatchHistory))
	mux.Handle("GET /v1/watch_history/{video_id}", s.requireAuth(s.syncGetWatchHistoryItem))
	mux.Handle("PATCH /v1/watch_history/{video_id}", s.requireAuth(s.syncUpdateWatchHistoryItem))
	mux.Handle("DELETE /v1/watch_history/{video_id}", s.requireAuth(s.syncRemoveWatchHistoryItem))

	mux.HandleFunc("POST /login", s.pipedLogin)
	mux.HandleFunc("POST /register", s.pipedRegister)
	mux.Handle("POST /user/delete", s.requireAuth(s.pipedDeleteAccount))
	mux.Handle("GET /feed", s.requireAuth(s.pipedFeed))
	mux.Handle("GET /subscribed", s.requireAuth(s.pipedSubscribed))
	mux.Handle("GET /subscriptions", s.requireAuth(s.pipedSubscriptions))
	mux.Handle("POST /subscribe", s.requireAuth(s.pipedSubscribe))
	mux.Handle("POST /unsubscribe", s.requireAuth(s.pipedUnsubscribe))
	mux.Handle("POST /import", s.requireAuth(s.pipedImportSubscriptions))
	mux.Handle("POST /import/playlist", s.requireAuth(s.pipedClonePlaylist))
	mux.Handle("GET /user/playlists", s.requireAuth(s.pipedGetPlaylists))
	mux.Handle("POST /user/playlists/create", s.requireAuth(s.pipedCreatePlaylist))
	mux.Handle("POST /user/playlists/rename", s.requireAuth(s.pipedRenamePlaylist))
	mux.Handle("PATCH /user/playlists/description", s.requireAuth(s.pipedPlaylistDescription))
	mux.Handle("POST /user/playlists/delete", s.requireAuth(s.pipedDeletePlaylist))
	mux.Handle("POST /user/playlists/add", s.requireAuth(s.pipedAddToPlaylist))
	mux.Handle("POST /user/playlists/remove", s.requireAuth(s.pipedRemoveFromPlaylist))
	mux.Handle("GET /playlists/{playlist_id}", s.requireAuth(s.pipedGetPlaylist))

	var handler http.Handler = mux
	if s.cfg.BasePath != "" {
		handler = http.StripPrefix(s.cfg.BasePath, mux)
	}
	return corsAndLog(handler)
}

func corsAndLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("OK"))
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"api":          map[string]string{"libretube-sync": version},
		"version":      version,
		"oidc":         false,
		"capabilities": map[string]bool{"oidc": false},
	})
}

const version = "1.0.0"

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(message))
		return
	}
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(r *http.Request, value any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(value)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		port := envOr("PORT", "8080")
		if addr := envOr("LISTEN_ADDR", ""); strings.HasPrefix(addr, ":") {
			port = strings.TrimPrefix(addr, ":")
		}
		resp, err := http.Get("http://127.0.0.1:" + port + "/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	server, err := newServer(cfg)
	if err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           server.handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("invidious-libretube-sync %s listening on %s, Invidious at %s", version, cfg.ListenAddr, cfg.InvidiousURL)
	log.Fatal(httpServer.ListenAndServe())
}