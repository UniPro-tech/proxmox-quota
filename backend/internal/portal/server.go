package portal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

type Config struct {
	DatabaseURL string
	AuthURL     string
	AuthKey     string
	Origin      string
	Issuer      string
	PVEURL      string
	PVEToken    string
	PVEPool     string
	WebDir      string
	CheckEvery  time.Duration
}

type Server struct {
	db       store
	pve      *pve.Client
	origin   *url.URL
	authURL  *url.URL
	authKey  string
	authHTTP *http.Client
	issuer   string
	pool     string
	webDir   string
	check    time.Duration
	wake     chan struct{}

	grantsMu sync.Mutex
	grants   map[string]consoleGrant
}

func New(ctx context.Context, cfg Config) (*Server, error) {
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Hostname() == "" || origin.User != nil || (origin.EscapedPath() != "" && origin.EscapedPath() != "/") || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return nil, errors.New("WEB_PUBLIC_ORIGIN must be an origin")
	}
	origin.Path = ""
	if origin.Scheme == "https" && origin.Port() == "443" || origin.Scheme == "http" && origin.Port() == "80" {
		origin.Host = strings.TrimSuffix(origin.Host, ":"+origin.Port())
	}
	ip := net.ParseIP(origin.Hostname())
	if origin.Scheme != "https" && !(origin.Scheme == "http" && (origin.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
		return nil, errors.New("WEB_PUBLIC_ORIGIN must use HTTPS or loopback HTTP")
	}
	authURL, err := url.Parse(cfg.AuthURL)
	if err != nil || authURL.Host == "" || authURL.User != nil || authURL.Path != "" || authURL.RawQuery != "" || authURL.Fragment != "" ||
		authURL.Scheme != "http" && authURL.Scheme != "https" {
		return nil, errors.New("AUTH_INTERNAL_URL must be an origin")
	}
	if len(cfg.AuthKey) < 32 || cfg.Issuer == "" || !resourceID.MatchString(cfg.PVEPool) {
		return nil, errors.New("configure INTERNAL_API_KEY, UNIQUE_OIDC_ISSUER and PROXMOX_POOL")
	}
	if cfg.DatabaseURL == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	if cfg.CheckEvery < time.Second || cfg.CheckEvery > 10*time.Second {
		return nil, errors.New("console recheck must be between 1 and 10 seconds")
	}
	client, err := pve.New(cfg.PVEURL, cfg.PVEToken)
	if err != nil {
		return nil, err
	}
	dbConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, errors.New("invalid DATABASE_URL")
	}
	dbConfig.MaxConns = 20
	db, err := pgxpool.NewWithConfig(ctx, dbConfig)
	if err != nil {
		return nil, err
	}
	s := &Server{db: store{db}, pve: client, origin: origin, authURL: authURL, authKey: cfg.AuthKey,
		authHTTP: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}, issuer: cfg.Issuer, pool: cfg.PVEPool, webDir: cfg.WebDir, check: cfg.CheckEvery,
		wake: make(chan struct{}, 1), grants: map[string]consoleGrant{}}
	if err := s.db.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Server) Close() { s.db.db.Close() }

func (s *Server) introspect(ctx context.Context, cookie string) (identity, error) {
	var who identity
	if cookie == "" {
		return who, errLogin
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.authURL.String()+"/internal/session", nil)
	if err != nil {
		return who, errAuth
	}
	req.Header.Set("Authorization", "Bearer "+s.authKey)
	req.Header.Set("Cookie", cookie)
	resp, err := s.authHTTP.Do(req)
	if err != nil {
		return who, errAuth
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return who, errLogin
	case http.StatusForbidden:
		return who, errForbidden
	case http.StatusOK:
	default:
		return who, errAuth
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&who)
	if err != nil || who.Issuer != s.issuer || who.Subject == "" || len(who.Subject) > 255 ||
		who.SessionID == "" || !who.ExpiresAt.After(time.Now()) ||
		who.Role != "admin" && who.Role != "user" {
		return identity{}, errForbidden
	}
	return who, nil
}

type actorKey struct{}

func requestActor(r *http.Request) actor { return r.Context().Value(actorKey{}).(actor) }

func (s *Server) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != s.origin.String() {
			writeProblem(w, errForbidden)
			return
		}
		who, err := s.introspect(r.Context(), r.Header.Get("Cookie"))
		if err != nil {
			writeProblem(w, err)
			return
		}
		a, err := s.db.resolve(r.Context(), who)
		if err != nil {
			writeProblem(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
	})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeProblem(w http.ResponseWriter, err error) {
	var issue *problem
	if !errors.As(err, &issue) {
		slog.Error("portal request", "error", err)
		issue = &problem{500, "internal", "処理を完了できませんでした"}
	}
	writeJSON(w, issue.Status, issue)
}

func respond(w http.ResponseWriter, data any, err error) {
	if err != nil {
		writeProblem(w, err)
		return
	}
	writeJSON(w, 200, data)
}

func decode(w http.ResponseWriter, r *http.Request, into any) error {
	if media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); media != "application/json" {
		return bad("JSON で送信してください")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err != nil {
		return bad("リクエストのサイズが上限を超えています")
	}
	if value := bytes.TrimSpace(data); len(value) == 0 || value[0] != '{' {
		return bad("JSON オブジェクトで送信してください")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return bad("入力項目を確認してください")
	}
	if d.Decode(new(any)) != io.EOF {
		return bad("JSON の形式が無効です")
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id < 1 {
		return 0, errNotFound
	}
	return id, nil
}

func administrator(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestActor(r).admin() {
			writeProblem(w, errForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	api := http.NewServeMux()
	api.HandleFunc("GET /api/me", s.me)
	api.HandleFunc("GET /api/catalog", s.getCatalog)
	api.HandleFunc("GET /api/vms", s.listVMs)
	api.HandleFunc("POST /api/vms", s.submitOperation)
	api.HandleFunc("GET /api/vms/{id}", s.vmDetail)
	api.HandleFunc("GET /api/vms/{id}/metrics", s.metrics)
	api.HandleFunc("POST /api/vms/{id}/operations", s.submitOperation)
	api.HandleFunc("POST /api/vms/{id}/console", s.prepareConsole)
	api.HandleFunc("GET /api/operations", s.listOperations)
	api.HandleFunc("GET /api/admin/users", administrator(s.listUsers))
	api.HandleFunc("PUT /api/admin/users/{id}/quota", administrator(s.updateQuota))
	api.HandleFunc("GET /api/admin/policy", administrator(s.getPolicy))
	api.HandleFunc("PUT /api/admin/policy", administrator(s.updatePolicy))
	api.HandleFunc("GET /api/admin/catalog", administrator(s.getCatalog))
	api.HandleFunc("POST /api/admin/operations/{id}/resolve", administrator(s.resolveOperation))
	mux.Handle("/api/", s.authenticated(api))
	mux.Handle("/api/auth/", s.authProxy())
	mux.Handle("GET /ws/vms/{id}/{grant}", s.authenticated(http.HandlerFunc(s.relayConsole)))
	mux.HandleFunc("/ws/", http.NotFound)
	mux.HandleFunc("/internal/", http.NotFound)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.db.db.Ping(r.Context()); err != nil {
			writeJSON(w, 503, map[string]bool{"ok": false})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/", s.static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) authProxy() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(s.authURL)
			pr.Out.Host = s.origin.Host
			pr.Out.Header.Set("X-Forwarded-Proto", s.origin.Scheme)
			pr.Out.Header.Set("X-Forwarded-Host", s.origin.Host)
			pr.Out.Header.Del("Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { writeProblem(w, errAuth) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/api/auth/callback/unique":
			if r.Method == http.MethodGet {
				proxy.ServeHTTP(w, r)
				return
			}
		case "/api/auth/sign-in/social", "/api/auth/sign-out":
			if r.Method == http.MethodPost && r.Header.Get("Origin") == s.origin.String() {
				if r.URL.Path == "/api/auth/sign-in/social" {
					// Expose only the server-selected authorization-code flow.
					body, _ := json.Marshal(map[string]any{"provider": "unique", "disableRedirect": true,
						"callbackURL": s.origin.String() + "/", "errorCallbackURL": s.origin.String() + "/?loginError=true"})
					r.Body.Close()
					r.Body = io.NopCloser(bytes.NewReader(body))
					r.ContentLength = int64(len(body))
					r.Header.Set("Content-Type", "application/json")
				} else {
					r.Body = http.MaxBytesReader(w, r.Body, 4096)
				}
				proxy.ServeHTTP(w, r)
				return
			}
		}
		http.NotFound(w, r)
	})
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	origin := strings.Replace(s.origin.String(), "http", "ws", 1)
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; worker-src 'self' blob:; "+
			"connect-src 'self' "+origin+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.FileServer(http.Dir(s.webDir)).ServeHTTP(w, r)
		return
	}
	if ext := filepath.Ext(r.URL.Path); ext != "" {
		http.FileServer(http.Dir(s.webDir)).ServeHTTP(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	index := filepath.Join(s.webDir, "index.html")
	if _, err := os.Stat(index); err != nil {
		http.Error(w, "Build the Vite frontend first", 503)
		return
	}
	http.ServeFile(w, r, index)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	data, err := s.db.user(r.Context(), requestActor(r).ID)
	respond(w, data, err)
}

func (s *Server) getCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	data, _, err := s.catalog(ctx, requestActor(r).admin())
	if err == nil {
		for i := range data.Nodes {
			data.Nodes[i].KVMUnavailable = s.nodeLacksKVM(ctx, data.Nodes[i].ID)
		}
	}
	respond(w, data, err)
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	data, err := s.db.users(r.Context())
	respond(w, data, err)
}

func (s *Server) updateQuota(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	var limit Allocation
	if err == nil {
		err = decode(w, r, &limit)
	}
	if err == nil {
		err = s.db.setQuota(r.Context(), requestActor(r).ID, id, limit)
	}
	respond(w, map[string]bool{"ok": true}, err)
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	policy, err := s.db.policy(r.Context())
	respond(w, policy, err)
}

func (s *Server) updatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var policy Policy
	if err := decode(w, r, &policy); err != nil {
		writeProblem(w, err)
		return
	}
	if policy.Entries == nil || len(policy.Entries) > 5000 {
		writeProblem(w, bad("公開リソースの一覧を確認してください"))
		return
	}
	catalog, err := s.inventory(ctx)
	if err != nil {
		writeProblem(w, err)
		return
	}
	old, err := s.db.policy(ctx)
	if err != nil {
		writeProblem(w, err)
		return
	}
	current := map[Resource]bool{}
	for _, item := range old.Entries {
		current[item] = true
	}
	seen := map[Resource]bool{}
	for _, item := range policy.Entries {
		if seen[item] || !current[item] && !catalog.permits(item, "") {
			writeProblem(w, bad("重複または利用できない公開リソースがあります"))
			return
		}
		seen[item] = true
	}
	for _, item := range policy.Entries {
		if !seen[Resource{"node", item.Node, item.Node}] {
			writeProblem(w, bad("関連リソースを公開するには対応するノードを選択してください"))
			return
		}
	}
	err = s.db.setPolicy(ctx, requestActor(r).ID, policy)
	respond(w, map[string]bool{"ok": true}, err)
}

func (s *Server) listVMs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	data, err := allVMs(ctx, s.db.db, ownerScope(requestActor(r)))
	if err != nil {
		writeProblem(w, err)
		return
	}
	guests, _ := s.pve.Guests(ctx)
	var group errgroup.Group
	group.SetLimit(8)
	for i, vm := range data {
		if vm.State == "pending" {
			data[i].Power = "pending"
			continue
		}
		data[i].Power = "unavailable"
		group.Go(func() error {
			guest, err := guestNode(guests, vm.ID, false)
			if err != nil {
				return nil
			}
			config, err := s.pve.Config(ctx, guest.Node, vm.ID, false)
			if err != nil || !ownsConfig(config, vm.Marker) {
				return nil
			}
			data[i].Node, data[i].Power = guest.Node, guest.Status
			if guest.Status == "running" {
				if status, err := s.pve.Status(ctx, guest.Node, vm.ID); err == nil {
					data[i].Power = status.Power()
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	respond(w, data, nil)
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request) {
	ctx, who := r.Context(), requestActor(r)
	var before, vm int64
	var err error
	if value := r.URL.Query().Get("before"); value != "" {
		before, err = strconv.ParseInt(value, 10, 64)
		if err != nil || before <= 0 {
			writeProblem(w, bad("履歴のページを確認してください"))
			return
		}
	}
	if value := r.URL.Query().Get("vmId"); value != "" {
		vm, err = strconv.ParseInt(value, 10, 64)
		if err != nil || vm < 1 {
			writeProblem(w, errNotFound)
			return
		}
		if _, err := s.db.vm(ctx, vm, ownerScope(who)); err != nil {
			writeProblem(w, err)
			return
		}
	}
	data, err := s.db.operations(ctx, ownerScope(who), vm, before)
	respond(w, data, err)
}

var idempotencyKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,100}$`)

func (s *Server) resolveOperation(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, errNotFound)
		return
	}
	var input struct {
		Confirm bool   `json:"confirm"`
		Note    string `json:"note"`
	}
	if err := decode(w, r, &input); err != nil {
		writeProblem(w, err)
		return
	}
	note := strings.TrimSpace(input.Note)
	if !input.Confirm || note == "" || len(note) > 500 {
		writeProblem(w, bad("Proxmox VE で処理が終了したことを確認し、照合結果を記入してください"))
		return
	}
	respond(w, map[string]bool{"resolved": true}, s.resolveDispatch(r.Context(), id, note))
}

func (s *Server) submitOperation(w http.ResponseWriter, r *http.Request) {
	var input Input
	if err := decode(w, r, &input); err != nil {
		writeProblem(w, err)
		return
	}
	if retiredAction(input.Action) {
		writeProblem(w, errNotFound)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, bad("リクエスト ID が必要です"))
		return
	}
	if confirmRequired(input.Action) && !input.Confirm {
		writeProblem(w, bad("操作内容を確認してください"))
		return
	}
	raw, _ := json.Marshal(input)
	fingerprint := sha256.Sum256([]byte(fmt.Sprintf("%s\n%s", r.URL.Path, raw)))
	hash := hex.EncodeToString(fingerprint[:])
	by, ctx := requestActor(r), r.Context()
	old, err := existingOperation(ctx, s.db.db, by.ID, key, hash)
	if err != nil {
		writeProblem(w, err)
		return
	}
	if old != nil {
		if !by.admin() && old.OwnerID != by.ID {
			writeProblem(w, errNotFound)
			return
		}
		writeJSON(w, 202, old)
		return
	}
	var target VM
	var p plan
	if r.PathValue("id") == "" {
		target, p, err = s.newVM(ctx, by, input)
	} else {
		var id int64
		id, err = pathID(r, "id")
		if err == nil {
			target, p, err = s.existingVM(ctx, by, id, input)
		}
	}
	if err != nil {
		// The first request may have been admitted during preflight.
		if replay, replayErr := existingOperation(ctx, s.db.db, by.ID, key, hash); replayErr == nil && replay != nil && (by.admin() || replay.OwnerID == by.ID) {
			writeJSON(w, 202, replay)
			return
		}
		writeProblem(w, err)
		return
	}
	op, err := s.db.admit(ctx, by.ID, target, input.Action, key, hash, p, s.measureOwned)
	if err != nil {
		writeProblem(w, err)
		return
	}
	if !by.admin() && op.OwnerID != by.ID {
		writeProblem(w, errNotFound)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	writeJSON(w, 202, op)
}
