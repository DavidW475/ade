package cluster

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// TokenTTL is how long an enrollment token can be used.
const TokenTTL = 15 * time.Minute

// helloTimeout is how long the hub waits for a connected node's hello.
const helloTimeout = 10 * time.Second

var nodeNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// HubOptions configures the hub side.
type HubOptions struct {
	Store *store.Store
	CA    *CA
	// Pin is the pin of the hub's node listener certificate (put into tokens).
	Pin     string
	Version string
	Logger  *slog.Logger
	Now     func() time.Time
	// Heartbeat overrides HeartbeatInterval (tests); a node is offline after three missed ones.
	Heartbeat time.Duration
}

// Hub accepts enrollments and node connections and knows which nodes are online.
type Hub struct {
	opts HubOptions

	mu      sync.Mutex
	conns   map[string]*nodeConn
	fails   map[string][]time.Time // failed enrollments per IP
	nextID  uint64
	streams map[string]*pendingStream
}

type nodeConn struct {
	cancel    context.CancelFunc
	since     time.Time
	lastMsg   time.Time
	heartbeat Heartbeat
	remote    string

	ctx  context.Context
	ws   *websocket.Conn
	wmu  sync.Mutex // one writer at a time
	done chan struct{}
	// pending calls by ID (guarded by Hub.mu)
	pending map[uint64]chan *Result
}

// NewHub creates the hub side.
func NewHub(o HubOptions) *Hub {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = HeartbeatInterval
	}
	return &Hub{opts: o, conns: map[string]*nodeConn{}, fails: map[string][]time.Time{}, streams: map[string]*pendingStream{}}
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// NewToken creates an enrollment token (single use, TokenTTL). name fixes the node's name (” =
// the node chooses). The token contains the pin of the hub's certificate, so the node checks it
// is talking to this hub before it sends the token.
func (h *Hub) NewToken(ctx context.Context, name, by string) (string, time.Time, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name != "" && !nodeNameRE.MatchString(name) {
		return "", time.Time{}, apperr.Invalid("name: %q is invalid (lowercase letters, digits, . and -, at most 63)", name)
	}
	if name != "" {
		if _, err := h.opts.Store.GetNode(ctx, name); err == nil {
			return "", time.Time{}, apperr.Conflict("a node named %s already exists", name)
		}
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", time.Time{}, err
	}
	secret := base64.RawURLEncoding.EncodeToString(b)
	expires := h.opts.Now().Add(TokenTTL)
	if err := h.opts.Store.CreateNodeToken(ctx, hashSecret(secret), name, by, expires); err != nil {
		return "", time.Time{}, err
	}
	_ = h.opts.Store.DeleteExpiredNodeTokens(ctx, h.opts.Now())
	return EnrollPrefix + secret + "." + h.opts.Pin, expires, nil
}

// Handler serves the node listener: enrollment and connections.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+EnrollPath, h.handleEnroll)
	mux.HandleFunc("GET "+ConnectPath, h.handleConnect)
	mux.HandleFunc("GET "+StreamPath, h.handleStream)
	return mux
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// allow reports whether ip may try to enroll (at most 10 failures per minute).
func (h *Hub) allow(ip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := h.opts.Now().Add(-time.Minute)
	recent := h.fails[ip][:0]
	for _, t := range h.fails[ip] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	h.fails[ip] = recent
	return len(recent) < 10
}

func (h *Hub) fail(ip string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fails[ip] = append(h.fails[ip], h.opts.Now())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (h *Hub) handleEnroll(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !h.allow(ip) {
		writeErr(w, http.StatusTooManyRequests, "too many failed enrollments – try again in a minute")
		return
	}
	var req EnrollRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		h.fail(ip)
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	res, err := h.enroll(r.Context(), req)
	if err != nil {
		h.fail(ip)
		h.opts.Logger.Warn("node enrollment refused", "remote", r.RemoteAddr, "err", err)
		code := http.StatusBadRequest
		if errors.Is(err, apperr.ErrConflict) {
			code = http.StatusConflict
		}
		writeErr(w, code, err.Error())
		return
	}
	h.opts.Logger.Info("node enrolled", "node", res.Name, "id", res.NodeID, "remote", r.RemoteAddr)
	actx := store.WithAuditActor(r.Context(), store.AuditActor{Kind: store.ActorSystem, IP: ip})
	_ = h.opts.Store.Audit(actx, "node.enroll", "node:"+res.Name, "", map[string]any{"id": res.NodeID})
	writeJSON(w, http.StatusCreated, res)
}

func (h *Hub) enroll(ctx context.Context, req EnrollRequest) (*EnrollResponse, error) {
	secret := strings.TrimSpace(req.Token)
	if secret == "" || req.CSR == "" {
		return nil, apperr.Invalid("token and csr are required")
	}
	// Check the name before using the token, so a taken name doesn't burn the token.
	wish := strings.ToLower(strings.TrimSpace(req.Name))
	if wish != "" && !nodeNameRE.MatchString(wish) {
		return nil, apperr.Invalid("name: %q is invalid (lowercase letters, digits, . and -, at most 63)", wish)
	}
	if wish != "" {
		if _, err := h.opts.Store.GetNode(ctx, wish); err == nil {
			return nil, apperr.Conflict("a node named %s already exists", wish)
		}
	}
	tokenName, err := h.opts.Store.UseNodeToken(ctx, hashSecret(secret), h.opts.Now())
	if err != nil {
		return nil, err
	}
	name := tokenName // the admin's choice wins
	if name == "" {
		name = wish
	}
	if name == "" {
		return nil, apperr.Invalid("the node needs a name (--name)")
	}
	id := strings.ToLower(base64.RawURLEncoding.EncodeToString(randomBytes(6)))
	id = strings.NewReplacer("-", "a", "_", "b").Replace(id)
	certPEM, serial, notAfter, err := h.opts.CA.Sign([]byte(req.CSR), id, h.opts.Now())
	if err != nil {
		return nil, apperr.Invalid("%v", err)
	}
	if err := h.opts.Store.CreateNode(ctx, &store.Node{ID: id, Name: name, CertSerial: serial, CertExpires: notAfter}); err != nil {
		return nil, err
	}
	return &EnrollResponse{NodeID: id, Name: name, Cert: string(certPEM), CA: string(h.opts.CA.PEM)}, nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return b
}

// authenticate returns the node of a connection's client certificate: verified against the
// node CA by TLS, the serial must be the node's current one and the node not revoked.
func (h *Hub) authenticate(ctx context.Context, r *http.Request) (*store.Node, error) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return nil, errors.New("client certificate missing")
	}
	leaf := r.TLS.PeerCertificates[0]
	id, ok := strings.CutPrefix(leaf.Subject.CommonName, "node:")
	if !ok || id == "" {
		return nil, errors.New("not a node certificate")
	}
	n, err := h.opts.Store.GetNode(ctx, id)
	if err != nil || n.ID != id {
		return nil, errors.New("unknown node")
	}
	if n.Status == store.NodeRevoked {
		return nil, errors.New("node revoked")
	}
	if n.CertSerial != SerialHex(leaf) {
		return nil, errors.New("certificate replaced")
	}
	return n, nil
}

func (h *Hub) handleConnect(w http.ResponseWriter, r *http.Request) {
	n, err := h.authenticate(r.Context(), r)
	if err != nil {
		h.opts.Logger.Warn("node connection refused", "remote", r.RemoteAddr, "err", err)
		writeErr(w, http.StatusUnauthorized, "node not authorized: "+err.Error())
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	hctx, hcancel := context.WithTimeout(ctx, helloTimeout)
	var hello Message
	err = readJSON(hctx, c, &hello)
	hcancel()
	if err != nil || hello.Type != "hello" || hello.Hello == nil {
		_ = c.Close(websocket.StatusPolicyViolation, "hello expected")
		return
	}
	if hello.Hello.Protocol != ProtocolVersion {
		_ = writeMsg(ctx, c, Message{Type: "error", Error: "protocol version mismatch: the hub speaks " + itoa(ProtocolVersion) + " – update ADE on the node"})
		_ = c.Close(websocket.StatusPolicyViolation, "protocol version")
		return
	}
	caps, _ := json.Marshal(hello.Hello.Capabilities)
	now := h.opts.Now()
	if err := h.opts.Store.NodeSeen(ctx, n.ID, now, caps); err != nil {
		h.opts.Logger.Error("store node", "node", n.Name, "err", err)
	}
	nc := &nodeConn{cancel: cancel, since: now, lastMsg: now, remote: r.RemoteAddr,
		ctx: ctx, ws: c, done: make(chan struct{}), pending: map[uint64]chan *Result{}}
	defer close(nc.done)
	h.register(n.ID, nc)
	defer h.unregister(n.ID, nc)
	h.opts.Logger.Info("node online", "node", n.Name, "remote", r.RemoteAddr, "version", hello.Hello.Capabilities.Version)
	if err := writeMsg(ctx, c, Message{Type: "welcome", Welcome: &Welcome{
		NodeID: n.ID, Name: n.Name, HeartbeatMS: h.opts.Heartbeat.Milliseconds(), HubVersion: h.opts.Version,
		Draining: n.Status == store.NodeDraining,
	}}); err != nil {
		return
	}
	for {
		rctx, rcancel := context.WithTimeout(ctx, 3*h.opts.Heartbeat)
		var m Message
		err := readJSON(rctx, c, &m)
		rcancel()
		if err != nil {
			if ctx.Err() == nil {
				h.opts.Logger.Info("node offline", "node", n.Name, "reason", err)
			}
			return
		}
		h.mu.Lock()
		nc.lastMsg = h.opts.Now()
		h.mu.Unlock()
		if m.Type == "result" && m.Result != nil {
			h.mu.Lock()
			ch := nc.pending[m.Result.ID]
			delete(nc.pending, m.Result.ID)
			h.mu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
			continue
		}
		if m.Type == "heartbeat" && m.Heartbeat != nil {
			at := h.opts.Now()
			h.mu.Lock()
			nc.heartbeat = *m.Heartbeat
			h.mu.Unlock()
			if err := h.opts.Store.NodeSeen(ctx, n.ID, at, nil); err != nil && ctx.Err() == nil {
				h.opts.Logger.Error("store node", "node", n.Name, "err", err)
			}
		}
	}
}

func (h *Hub) register(id string, nc *nodeConn) {
	h.mu.Lock()
	old := h.conns[id]
	h.conns[id] = nc
	h.mu.Unlock()
	if old != nil {
		old.cancel() // a node has one connection; the newer one wins
	}
}

func (h *Hub) unregister(id string, nc *nodeConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// Only if it is still this connection (a reconnect may have replaced it).
	if h.conns[id] == nc {
		delete(h.conns, id)
	}
}

// NodeView is a node with its connection state.
type NodeView struct {
	*store.Node
	Online      bool       `json:"online"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	Remote      string     `json:"remote,omitempty"`
	Load        *Heartbeat `json:"load,omitempty"`
}

func (h *Hub) view(n *store.Node) *NodeView {
	v := &NodeView{Node: n}
	h.mu.Lock()
	defer h.mu.Unlock()
	if nc := h.conns[n.ID]; nc != nil && h.opts.Now().Sub(nc.lastMsg) < 3*h.opts.Heartbeat {
		since, hb := nc.since, nc.heartbeat
		v.Online, v.ConnectedAt, v.Remote, v.Load = true, &since, nc.remote, &hb
	}
	return v
}

// List returns all nodes with their connection state.
func (h *Hub) List(ctx context.Context) ([]*NodeView, error) {
	ns, err := h.opts.Store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*NodeView, len(ns))
	for i, n := range ns {
		out[i] = h.view(n)
	}
	return out, nil
}

// Get returns a node by ID or name.
func (h *Hub) Get(ctx context.Context, ref string) (*NodeView, error) {
	n, err := h.opts.Store.GetNode(ctx, ref)
	if err != nil {
		return nil, err
	}
	return h.view(n), nil
}

// SetDraining marks a node as draining (no new work) or active again.
func (h *Hub) SetDraining(ctx context.Context, ref string, draining bool) (*NodeView, error) {
	n, err := h.opts.Store.GetNode(ctx, ref)
	if err != nil {
		return nil, err
	}
	if n.Status == store.NodeRevoked {
		return nil, apperr.Conflict("node %s is revoked", n.Name)
	}
	status := store.NodeActive
	if draining {
		status = store.NodeDraining
	}
	if err := h.opts.Store.SetNodeStatus(ctx, n.ID, status); err != nil {
		return nil, err
	}
	return h.Get(ctx, n.ID)
}

// Revoke refuses the node's certificate from now on and ends its connection. A revoked node
// has to enroll again (with a new name or after removal).
func (h *Hub) Revoke(ctx context.Context, ref string) (*NodeView, error) {
	n, err := h.opts.Store.GetNode(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := h.opts.Store.SetNodeStatus(ctx, n.ID, store.NodeRevoked); err != nil {
		return nil, err
	}
	h.mu.Lock()
	nc := h.conns[n.ID]
	delete(h.conns, n.ID)
	h.mu.Unlock()
	if nc != nil {
		nc.cancel()
	}
	h.opts.Logger.Info("node revoked", "node", n.Name)
	return h.Get(ctx, n.ID)
}

func readJSON(ctx context.Context, c *websocket.Conn, v any) error {
	typ, data, err := c.Read(ctx)
	if err != nil {
		return err
	}
	if typ != websocket.MessageText {
		return errors.New("text message expected")
	}
	return json.Unmarshal(data, v)
}

func writeMsg(ctx context.Context, c *websocket.Conn, m Message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, data)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
