package cluster

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Files of an enrolled node in its data directory (all 0600 in a 0700 directory).
const (
	NodeDir           = "node"
	nodeStateFn       = "node.json"
	nodeKeyFn         = "node.key"
	nodeCertFn        = "node.crt"
	nodeHubCAFn       = "hub-node-ca.crt"
	maxBackoff        = time.Minute
	firstBackoff      = time.Second
	streamDialTimeout = 30 * time.Second
)

// NodeState is what a node remembers about its enrollment.
type NodeState struct {
	HubURL string `json:"hub_url"`
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	// Pin is the pin of the hub's certificate from the token: the node only talks to a hub
	// whose certificate has this key, or one with a certificate valid for its name.
	Pin string `json:"pin"`
}

// hubTLS returns the TLS configuration for talking to the hub at host.
func hubTLS(host, pin string, cert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Verified in VerifyConnection: a publicly valid certificate for host, or the pinned key.
		InsecureSkipVerify: true, //nolint:gosec // G402: replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("hub sent no certificate")
			}
			leaf := cs.PeerCertificates[0]
			if Pin(leaf) == pin {
				return nil
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter}); err == nil {
				return nil
			}
			return fmt.Errorf("hub certificate doesn't match the pin from the token (got %s)", Pin(leaf))
		},
	}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return cfg
}

func hubHost(hubURL string) (*url.URL, string, error) {
	u, err := url.Parse(strings.TrimSuffix(hubURL, "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, "", fmt.Errorf("hub URL %q: https://host:port expected", hubURL)
	}
	return u, u.Hostname(), nil
}

// Enroll enrolls this machine at the hub with the token and stores key, certificate and state
// in dir.
func Enroll(ctx context.Context, dir, hubURL, token, name string) (*NodeState, error) {
	secret, pin, err := ParseToken(token)
	if err != nil {
		return nil, err
	}
	u, host, err := hubHost(hubURL)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, nodeStateFn)); err == nil {
		return nil, fmt.Errorf("this machine is already enrolled (%s) – remove it to enroll again", filepath.Join(dir, nodeStateFn))
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: name}}, key)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(EnrollRequest{Token: secret, Name: name, CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))})
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: hubTLS(host, pin, nil)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String()+EnrollPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach the hub: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusCreated {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = res.Status
		}
		return nil, fmt.Errorf("hub refused the enrollment: %s", e.Error)
	}
	var er EnrollResponse
	if err := json.Unmarshal(data, &er); err != nil {
		return nil, fmt.Errorf("hub answer: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	st := &NodeState{HubURL: u.String(), NodeID: er.NodeID, Name: er.Name, Pin: pin}
	stateJSON, _ := json.MarshalIndent(st, "", "  ")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for fn, content := range map[string][]byte{
		nodeKeyFn:   pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		nodeCertFn:  []byte(er.Cert),
		nodeHubCAFn: []byte(er.CA),
		nodeStateFn: stateJSON,
	} {
		if err := os.WriteFile(filepath.Join(dir, fn), content, 0o600); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// LoadNode reads the enrollment of this machine from dir.
func LoadNode(dir string) (*NodeState, *tls.Certificate, error) {
	data, err := os.ReadFile(filepath.Join(dir, nodeStateFn)) //nolint:gosec // G304: path in the data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, errors.New("this machine is not enrolled as a node – run `ade node enroll <hub-url> --token …` first")
	}
	if err != nil {
		return nil, nil, err
	}
	var st NodeState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", nodeStateFn, err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, nodeCertFn), filepath.Join(dir, nodeKeyFn))
	if err != nil {
		return nil, nil, fmt.Errorf("node certificate: %w", err)
	}
	return &st, &cert, nil
}

// ClientOptions configures the node's connection to the hub.
type ClientOptions struct {
	Dir string
	// Capabilities and Load are asked for at every hello and heartbeat.
	Capabilities func() Capabilities
	Load         func() Heartbeat
	Logger       *slog.Logger
	// OnWelcome runs after every accepted hello (optional).
	OnWelcome func(Welcome)
	// Backoff overrides the first reconnect delay (tests).
	Backoff time.Duration
	// Handlers serve the hub's RPCs by method; Streams its byte streams by kind.
	Handlers map[string]Handler
	Streams  map[string]StreamHandler
}

// RunNode keeps the node connected to the hub until ctx ends: hello, heartbeats, reconnect with
// backoff. An authorization error (revoked, replaced) is returned, other errors are retried.
func RunNode(ctx context.Context, o ClientOptions) error {
	st, cert, err := LoadNode(o.Dir)
	if err != nil {
		return err
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Backoff == 0 {
		o.Backoff = firstBackoff
	}
	backoff := o.Backoff
	for {
		started := time.Now()
		err := connectOnce(ctx, st, cert, o)
		if ctx.Err() != nil {
			return nil
		}
		var refused *refusedError
		if errors.As(err, &refused) {
			return err
		}
		if time.Since(started) > time.Minute {
			backoff = o.Backoff
		}
		o.Logger.Warn("hub connection lost – reconnecting", "hub", st.HubURL, "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// refusedError is a refusal by the hub that retrying won't fix.
type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }

func connectOnce(ctx context.Context, st *NodeState, cert *tls.Certificate, o ClientOptions) error {
	u, host, err := hubHost(st.HubURL)
	if err != nil {
		return &refusedError{err.Error()}
	}
	u.Scheme = "wss"
	httpc := &http.Client{Transport: &http.Transport{TLSClientConfig: hubTLS(host, st.Pin, cert)}}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	c, res, err := websocket.Dial(dctx, u.String()+ConnectPath, &websocket.DialOptions{HTTPClient: httpc, CompressionMode: websocket.CompressionDisabled})
	cancel()
	code := 0
	if res != nil {
		code = res.StatusCode
		if res.Body != nil {
			_ = res.Body.Close()
		}
	}
	if err != nil {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return &refusedError{"the hub refused this node (revoked or replaced) – enroll again"}
		}
		return err
	}
	defer func() { _ = c.CloseNow() }()
	if err := writeMsg(ctx, c, Message{Type: "hello", Hello: &Hello{Protocol: ProtocolVersion, Capabilities: o.Capabilities()}}); err != nil {
		return err
	}
	wctx, wcancel := context.WithTimeout(ctx, 30*time.Second)
	var m Message
	err = readJSON(wctx, c, &m)
	wcancel()
	if err != nil {
		return err
	}
	if m.Type == "error" {
		return &refusedError{"hub: " + m.Error}
	}
	if m.Type != "welcome" || m.Welcome == nil {
		return errors.New("hub sent no welcome")
	}
	o.Logger.Info("connected to the hub", "hub", st.HubURL, "node", m.Welcome.Name, "hub_version", m.Welcome.HubVersion)
	if o.OnWelcome != nil {
		o.OnWelcome(*m.Welcome)
	}
	interval := time.Duration(m.Welcome.HeartbeatMS) * time.Millisecond
	if interval <= 0 {
		interval = HeartbeatInterval
	}
	cctx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()
	var wmu sync.Mutex
	send := func(m Message) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeMsg(cctx, c, m)
	}
	readErr := make(chan error, 1)
	go func() { readErr <- serveHub(cctx, c, st, cert, o, send) }()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case err := <-readErr:
			if ctx.Err() != nil {
				_ = c.Close(websocket.StatusNormalClosure, "node stops")
				return nil
			}
			return fmt.Errorf("the hub closed the connection: %w", err)
		case <-t.C:
			hb := Heartbeat{}
			if o.Load != nil {
				hb = o.Load()
			}
			if err := send(Message{Type: "heartbeat", Heartbeat: &hb}); err != nil {
				return err
			}
		}
	}
}

// Handler serves an RPC on the node: params in, a JSON-encodable answer out.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// StreamHandler serves a byte stream the hub opened; it returns when the stream is done.
type StreamHandler func(ctx context.Context, params json.RawMessage, conn net.Conn) error

// serveHub reads the hub's calls and stream requests until the connection ends.
func serveHub(ctx context.Context, c *websocket.Conn, st *NodeState, cert *tls.Certificate, o ClientOptions, send func(Message) error) error {
	for {
		var m Message
		if err := readJSON(ctx, c, &m); err != nil {
			return err
		}
		switch {
		case m.Type == "call" && m.Call != nil:
			go func(call Call) {
				res := runCall(ctx, o.Handlers, call)
				if err := send(Message{Type: "result", Result: res}); err != nil {
					o.Logger.Warn("send result", "method", call.Method, "err", err)
				}
			}(*m.Call)
		case m.Type == "stream" && m.Stream != nil:
			go func(req StreamReq) {
				if err := serveStream(ctx, st, cert, o, req); err != nil {
					o.Logger.Warn("stream", "kind", req.Kind, "err", err)
				}
			}(*m.Stream)
		}
	}
}

func runCall(ctx context.Context, handlers map[string]Handler, call Call) *Result {
	res := &Result{ID: call.ID}
	h := handlers[call.Method]
	if h == nil {
		res.Error, res.Kind = "unknown method "+call.Method+" – update ADE on the node", "invalid"
		return res
	}
	if call.TimeoutMS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(call.TimeoutMS)*time.Millisecond)
		defer cancel()
	}
	v, err := h(ctx, call.Params)
	if err != nil {
		res.Error, res.Kind = err.Error(), errorKind(err)
		return res
	}
	if v != nil {
		raw, err := json.Marshal(v)
		if err != nil {
			res.Error = "encode answer: " + err.Error()
			return res
		}
		res.Value = raw
	}
	return res
}

// serveStream dials the stream connection back to the hub and runs its handler on it.
func serveStream(ctx context.Context, st *NodeState, cert *tls.Certificate, o ClientOptions, req StreamReq) error {
	h := o.Streams[req.Kind]
	if h == nil {
		return fmt.Errorf("unknown stream %s", req.Kind)
	}
	u, host, err := hubHost(st.HubURL)
	if err != nil {
		return err
	}
	u.Scheme = "wss"
	httpc := &http.Client{Transport: &http.Transport{TLSClientConfig: hubTLS(host, st.Pin, cert)}}
	dctx, cancel := context.WithTimeout(ctx, streamDialTimeout)
	c, res, err := websocket.Dial(dctx, u.String()+StreamPath+"?id="+url.QueryEscape(req.ID),
		&websocket.DialOptions{HTTPClient: httpc, CompressionMode: websocket.CompressionDisabled})
	cancel()
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return err
	}
	c.SetReadLimit(-1)
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	conn := websocket.NetConn(sctx, c, websocket.MessageBinary)
	defer func() { _ = conn.Close() }()
	return h(sctx, req.Params, conn)
}
