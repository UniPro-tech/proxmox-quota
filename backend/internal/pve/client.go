package pve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type Client struct {
	base  string
	token string
	User  string
	http  *http.Client
}

func New(base, token string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname()))) {
		return nil, errors.New("PROXMOX_URL must be HTTPS or loopback HTTP")
	}
	token = strings.TrimPrefix(token, "PVEAPIToken=")
	user, secret, ok := strings.Cut(token, "=")
	if !ok || !strings.Contains(user, "!") || !strings.Contains(user, "@") || secret == "" || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("PROXMOX_TOKEN must be a dedicated API token")
	}
	return &Client{
		base:  strings.TrimSuffix(strings.TrimRight(u.String(), "/"), "/api2/json") + "/api2/json",
		token: "PVEAPIToken=" + token, User: user,
		http: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

type HTTPError struct {
	Status int
}

func (e *HTTPError) Error() string { return fmt.Sprintf("Proxmox API HTTP %d", e.Status) }

func Rejected(err error) bool {
	var api *HTTPError
	if !errors.As(err, &api) {
		return false
	}
	switch api.Status {
	case 400, 401, 403, 404, 409, 422:
		return true
	}
	return false
}

func Path(parts ...string) string {
	var s strings.Builder
	for _, part := range parts {
		s.WriteByte('/')
		s.WriteString(url.PathEscape(part))
	}
	return s.String()
}

func VMPath(node string, id int64, sub ...string) string {
	return Path(append([]string{"nodes", node, "qemu", strconv.FormatInt(id, 10)}, sub...)...)
}

func (c *Client) Call(ctx context.Context, method, path string, params url.Values, result any) error {
	address := c.base + path
	var body io.Reader
	if method == http.MethodGet || method == http.MethodDelete {
		if len(params) != 0 {
			address += "?" + params.Encode()
		}
	} else {
		body = strings.NewReader(params.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("Proxmox API connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &HTTPError{Status: resp.StatusCode}
	}
	var answer struct{ Data json.RawMessage }
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 12<<20))
	if err := decoder.Decode(&answer); err != nil || len(answer.Data) == 0 {
		return errors.New("invalid Proxmox response")
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(answer.Data, result)
}

func (c *Client) Get(ctx context.Context, path string, params url.Values, result any) error {
	return c.Call(ctx, http.MethodGet, path, params, result)
}

type Bool bool

func (b *Bool) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", "1", `"1"`:
		*b = true
	case "false", "0", `"0"`, "null":
		*b = false
	default:
		return errors.New("invalid Proxmox boolean")
	}
	return nil
}

type Config map[string]json.RawMessage

func (c Config) Text(key string) string {
	raw := c[key]
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func (c Config) Number(key string, fallback int64) (int64, error) {
	if c.Text(key) == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(c.Text(key), 10, 64)
	if err != nil || n < 1 {
		return 0, errors.New("invalid VM resource value")
	}
	return n, nil
}

type Guest struct {
	ID       int64 `json:"vmid"`
	Node     string
	Type     string
	Name     string
	Status   string
	Template Bool
}

func (c *Client) Guests(ctx context.Context) ([]Guest, error) {
	var guests []Guest
	err := c.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &guests)
	return guests, err
}

func (c *Client) Config(ctx context.Context, node string, id int64, current bool) (Config, error) {
	var config Config
	var params url.Values
	if current {
		params = url.Values{"current": {"1"}}
	}
	err := c.Get(ctx, VMPath(node, id, "config"), params, &config)
	return config, err
}

type Status struct {
	Status     string  `json:"status"`
	QMPStatus  string  `json:"qmpstatus"`
	CPU        float64 `json:"cpu"`
	Memory     int64   `json:"mem"`
	MaxMemory  int64   `json:"maxmem"`
	Disk       int64   `json:"disk"`
	MaxDisk    int64   `json:"maxdisk"`
	DiskRead   int64   `json:"diskread"`
	DiskWrite  int64   `json:"diskwrite"`
	NetworkIn  int64   `json:"netin"`
	NetworkOut int64   `json:"netout"`
	Uptime     int64   `json:"uptime"`
	HA         struct {
		Managed Bool `json:"managed"`
	} `json:"ha"`
}

func (s Status) Power() string {
	if s.QMPStatus == "paused" || s.QMPStatus == "suspended" {
		return "paused"
	}
	return s.Status
}

func (c *Client) Status(ctx context.Context, node string, id int64) (Status, error) {
	var status Status
	err := c.Get(ctx, VMPath(node, id, "status", "current"), nil, &status)
	return status, err
}

type Storage struct {
	ID      string `json:"storage"`
	Type    string `json:"type"`
	Content string `json:"content"`
	Active  Bool   `json:"active"`
	Shared  Bool   `json:"shared"`
}

func (s Storage) Supports(content string) bool {
	for _, item := range strings.Split(s.Content, ",") {
		if item == content {
			return true
		}
	}
	return false
}

type Volume struct {
	ID     string `json:"volid"`
	VMID   int64  `json:"vmid"`
	Size   int64  `json:"size"`
	Approx int64  `json:"approximate-size"`
}

func (c *Client) Volumes(ctx context.Context, node, storage, content string, vmID int64) ([]Volume, error) {
	params := url.Values{"content": {content}}
	if vmID != 0 {
		params.Set("vmid", strconv.FormatInt(vmID, 10))
	}
	var volumes []Volume
	err := c.Get(ctx, Path("nodes", node, "storage", storage, "content"), params, &volumes)
	return volumes, err
}

type Feature struct {
	Available Bool `json:"hasFeature"`
	Nodes     []string
}

func (c *Client) Feature(ctx context.Context, node string, id int64, name string) (Feature, error) {
	var feature Feature
	err := c.Get(ctx, VMPath(node, id, "feature"), url.Values{"feature": {name}}, &feature)
	return feature, err
}

type Task struct {
	TokenID   string `json:"tokenid"`
	UPID      string
	User      string
	Type      string
	ID        string
	Status    string
	Exit      string `json:"exitstatus"`
	StartTime int64  `json:"starttime"`
}

func (t Task) Principal() string {
	if t.TokenID != "" {
		return t.User + "!" + t.TokenID
	}
	return t.User
}

// TaskRef validates the format and extracts the node, worker and VM ID.
func TaskRef(upid string) (node, worker, id string, ok bool) {
	fields := strings.Split(upid, ":")
	if len(fields) < 9 || fields[0] != "UPID" || len(upid) > 512 || strings.ContainsAny(upid, " /\\?#\r\n") {
		return "", "", "", false
	}
	return fields[1], fields[5], fields[6], fields[1] != "" && fields[5] != "" && fields[6] != ""
}

func (c *Client) Task(ctx context.Context, upid string) (Task, error) {
	var task Task
	node, _, _, ok := TaskRef(upid)
	if !ok {
		return task, errors.New("invalid UPID")
	}
	err := c.Get(ctx, Path("nodes", node, "tasks", upid, "status"), nil, &task)
	return task, err
}

type Console struct {
	Ticket   string      `json:"ticket"`
	Password string      `json:"password"`
	Port     json.Number `json:"port"`
}

func (c *Client) OpenConsole(ctx context.Context, node string, id int64) (Console, error) {
	var console Console
	err := c.Call(ctx, http.MethodPost, VMPath(node, id, "vncproxy"), url.Values{"websocket": {"1"}}, &console)
	port, portErr := console.Port.Int64()
	if err == nil && (console.Ticket == "" || portErr != nil || port < 5900 || port > 5999) {
		err = errors.New("invalid VNC ticket")
	}
	if console.Password == "" {
		// Older PVE versions use the ticket as the VNC password.
		console.Password = console.Ticket
	}
	return console, err
}

func (c *Client) DialConsole(ctx context.Context, node string, id int64, console Console) (*websocket.Conn, error) {
	base, _ := url.Parse(c.base)
	switch base.Scheme {
	case "https":
		base.Scheme = "wss"
	case "http":
		base.Scheme = "ws"
	}
	params := url.Values{"port": {console.Port.String()}, "vncticket": {console.Ticket}}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Subprotocols: []string{"binary"}}
	conn, resp, err := dialer.DialContext(ctx, base.String()+VMPath(node, id, "vncwebsocket")+"?"+params.Encode(),
		http.Header{"Authorization": {c.token}})
	if resp != nil && err != nil {
		resp.Body.Close()
		return nil, fmt.Errorf("Proxmox console handshake HTTP %d", resp.StatusCode)
	}
	if err != nil {
		return nil, errors.New("Proxmox console connection failed")
	}
	return conn, nil
}
