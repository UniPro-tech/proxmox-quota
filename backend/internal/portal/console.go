package portal

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
	"github.com/gorilla/websocket"
)

type consoleGrant struct {
	identity
	VMID    int64
	Node    string
	Expires time.Time
	Proxy   pve.Console
}

func graphDisplay(config pve.Config) bool {
	vga, _, _ := strings.Cut(config.Text("vga"), ",")
	vga = strings.TrimPrefix(vga, "type=")
	return vga != "none" && !strings.HasPrefix(vga, "serial")
}

func (s *Server) consoleVM(ctx context.Context, a actor, id int64) (VM, string, error) {
	vm, err := s.db.vm(ctx, id, ownerScope(a))
	if err != nil {
		return vm, "", err
	}
	if vm.State != "active" {
		return vm, "", errNotFound
	}
	guest, conf, err := s.liveVM(ctx, vm)
	if err != nil {
		return vm, "", unavailableGuest(err)
	}
	if !a.admin() {
		policy, err := s.db.policy(ctx)
		if err != nil {
			return vm, "", err
		}
		allowed := false
		for _, r := range policy.Entries {
			if r == (Resource{"node", guest.Node, guest.Node}) {
				allowed = true
			}
		}
		if !allowed {
			return vm, "", errForbidden
		}
	}
	status, err := s.pve.Status(ctx, guest.Node, id)
	if err != nil {
		return vm, "", errUpstream
	}
	if !graphDisplay(conf) || status.Status != "running" {
		return vm, "", bad("グラフィックコンソールを利用するには VM を起動してください")
	}
	return vm, guest.Node, nil
}

func (s *Server) reserveGrant(who identity, id int64, node string) (string, error) {
	now := time.Now()
	s.grantsMu.Lock()
	defer s.grantsMu.Unlock()
	perSession := 0
	for key, grant := range s.grants {
		if !grant.Expires.After(now) {
			delete(s.grants, key)
			continue
		}
		if grant.SessionID == who.SessionID {
			perSession++
		}
	}
	if perSession >= 4 || len(s.grants) >= 128 {
		return "", &problem{429, "console_limit", "接続要求が多すぎます。少し待ってやり直してください"}
	}
	key := token()
	s.grants[key] = consoleGrant{identity: who, VMID: id, Node: node, Expires: now.Add(9 * time.Second)}
	return key, nil
}

func (s *Server) prepareConsole(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeProblem(w, err)
		return
	}
	ctx, a := r.Context(), requestActor(r)
	_, node, err := s.consoleVM(ctx, a, id)
	if err != nil {
		writeProblem(w, err)
		return
	}
	handle, err := s.reserveGrant(a.identity, id, node)
	if err != nil {
		writeProblem(w, err)
		return
	}
	proxy, err := s.pve.OpenConsole(ctx, node, id)
	s.grantsMu.Lock()
	if err != nil {
		delete(s.grants, handle)
		s.grantsMu.Unlock()
		slog.Warn("Proxmox console preparation", "vm", id, "error", err)
		writeProblem(w, errUpstream)
		return
	}
	grant, ok := s.grants[handle]
	if !ok || !grant.Expires.After(time.Now()) {
		delete(s.grants, handle)
		s.grantsMu.Unlock()
		writeProblem(w, &problem{http.StatusServiceUnavailable, "console_expired", "接続の準備がタイムアウトしました。接続し直してください"})
		return
	}
	grant.Proxy = proxy
	s.grants[handle] = grant
	s.grantsMu.Unlock()
	writeJSON(w, 200, map[string]string{
		"path": "/ws/vms/" + strconv.FormatInt(id, 10) + "/" + handle, "password": proxy.Password,
	})
}

func (s *Server) consumeGrant(key string, who identity, id int64, node string) (consoleGrant, bool) {
	s.grantsMu.Lock()
	defer s.grantsMu.Unlock()
	grant, ok := s.grants[key]
	if !ok || grant.VMID != id || grant.Node != node || grant.SessionID != who.SessionID ||
		grant.Subject != who.Subject || grant.Issuer != who.Issuer || grant.Proxy.Ticket == "" ||
		!grant.Expires.After(time.Now()) {
		return consoleGrant{}, false
	}
	delete(s.grants, key)
	return grant, true
}

func (s *Server) relayConsole(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != s.origin.String() {
		writeProblem(w, errForbidden)
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeProblem(w, err)
		return
	}
	a := requestActor(r)
	_, node, err := s.consoleVM(r.Context(), a, id)
	if err != nil {
		writeProblem(w, err)
		return
	}
	grant, ok := s.consumeGrant(r.PathValue("grant"), a.identity, id, node)
	if !ok {
		writeProblem(w, errForbidden)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), a.ExpiresAt)
	defer cancel()
	upstream, err := s.pve.DialConsole(ctx, node, id, grant.Proxy)
	if err != nil {
		slog.Warn("Proxmox console connection", "vm", id, "error", err)
		writeProblem(w, errUpstream)
		return
	}
	defer upstream.Close()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true },
		Subprotocols: []string{"binary"}, HandshakeTimeout: 5 * time.Second}
	browser, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer browser.Close()
	browser.SetReadLimit(2 << 20)
	upstream.SetReadLimit(64 << 20)
	finished := make(chan struct{}, 2)
	go relayFrames(browser, upstream, finished)
	go relayFrames(upstream, browser, finished)

	ticker := time.NewTicker(s.check)
	defer ticker.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	closePolicy := func() {
		_ = browser.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "コンソールのアクセス権が失効しました"),
			time.Now().Add(time.Second))
	}
	cookie := r.Header.Get("Cookie")
	for {
		select {
		case <-finished:
			return
		case <-ctx.Done():
			closePolicy()
			return
		case <-ping.C:
			if err := browser.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
				return
			}
		case <-ticker.C:
			check, end := context.WithTimeout(ctx, 5*time.Second)
			who, err := s.introspect(check, cookie)
			if err == nil && who.SessionID == a.SessionID && who.Issuer == a.Issuer && who.Subject == a.Subject {
				_, currentNode, checkErr := s.consoleVM(check, actor{identity: who, ID: a.ID}, id)
				if checkErr == nil && currentNode == node {
					end()
					continue
				}
			}
			end()
			closePolicy()
			return
		}
	}
}

func relayFrames(dst, src *websocket.Conn, done chan<- struct{}) {
	defer func() { done <- struct{}{} }()
	for {
		kind, reader, err := src.NextReader()
		if err != nil || kind != websocket.BinaryMessage {
			return
		}
		if err := dst.SetWriteDeadline(time.Now().Add(8 * time.Second)); err != nil {
			return
		}
		writer, err := dst.NextWriter(kind)
		if err != nil {
			return
		}
		_, copyErr := io.Copy(writer, reader)
		if err := writer.Close(); copyErr != nil || err != nil {
			return
		}
	}
}
