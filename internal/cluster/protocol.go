// Package cluster connects nodes to a hub (M16, ADR-047, doc/multi-host.md): enrollment with a
// one-time token, client certificates from the hub's node CA, and the node connection with
// hello and heartbeats. The hub side is Hub; the node side is in Client.
package cluster

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ProtocolVersion is the version of the node connection; the hub refuses others.
const ProtocolVersion = 1

// Paths on the hub's node listener.
const (
	EnrollPath  = "/node/enroll"
	ConnectPath = "/node/connect"
	// StreamPath is dialed by the node for a byte stream the hub asked for (?id=<stream>).
	StreamPath = "/node/stream"
)

// HeartbeatInterval is how often a node reports; after OfflineAfter without a message the hub
// counts it as offline.
const (
	HeartbeatInterval = 10 * time.Second
	OfflineAfter      = 3 * HeartbeatInterval
)

// EnrollPrefix starts enrollment tokens: ade_node_<secret>.<hub key pin>.
const EnrollPrefix = "ade_node_"

// Capabilities describe a node (hello).
type Capabilities struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	// ContainerRuntime is e.g. "docker 27.3.1" or "podman 5.2.0" ('' = none).
	ContainerRuntime string   `json:"container_runtime,omitempty"`
	CPUs             int      `json:"cpus"`
	MemoryMB         int64    `json:"memory_mb,omitempty"`
	DiskFreeMB       int64    `json:"disk_free_mb,omitempty"`
	Labels           []string `json:"labels,omitempty"`
	MaxSessions      int      `json:"max_sessions,omitempty"`
	// Agents are the installed agent CLIs with their versions.
	Agents map[string]string `json:"agents,omitempty"`
	// Version is the node's ADE version.
	Version string `json:"version"`
}

// Message is a message on the node connection (JSON text frames).
type Message struct {
	// Type is hello (node → hub), welcome (hub → node), heartbeat (node → hub), call (hub →
	// node), result (node → hub), stream (hub → node: dial StreamPath) or error.
	Type      string     `json:"type"`
	Call      *Call      `json:"call,omitempty"`
	Result    *Result    `json:"result,omitempty"`
	Stream    *StreamReq `json:"stream,omitempty"`
	Hello     *Hello     `json:"hello,omitempty"`
	Welcome   *Welcome   `json:"welcome,omitempty"`
	Heartbeat *Heartbeat `json:"heartbeat,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Hello is the node's first message.
type Hello struct {
	Protocol     int          `json:"protocol"`
	Capabilities Capabilities `json:"capabilities"`
}

// Welcome answers a hello.
type Welcome struct {
	NodeID      string `json:"node_id"`
	Name        string `json:"name"`
	HeartbeatMS int64  `json:"heartbeat_ms"`
	HubVersion  string `json:"hub_version"`
	Draining    bool   `json:"draining,omitempty"`
}

// Heartbeat reports the node's load.
type Heartbeat struct {
	Sessions  int     `json:"sessions"`
	Load1     float64 `json:"load1,omitempty"`
	MemFreeMB int64   `json:"mem_free_mb,omitempty"`
}

// EnrollRequest is the body of POST /node/enroll.
type EnrollRequest struct {
	// Token is the secret part of the enrollment token.
	Token string `json:"token"`
	// Name is the node's wish ('' = the token's name or the host name).
	Name string `json:"name,omitempty"`
	// CSR is the certificate request (PEM) for the node's key.
	CSR string `json:"csr"`
}

// EnrollResponse is the answer of POST /node/enroll.
type EnrollResponse struct {
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	// Cert is the node's client certificate (PEM), CA the hub's node CA (PEM).
	Cert string `json:"cert"`
	CA   string `json:"ca"`
}

// Pin returns the pin of a certificate: SHA-256 of its public key (SPKI), hex.
func Pin(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// ParseToken splits an enrollment token into its secret and the hub's key pin.
func ParseToken(t string) (secret, pin string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(t), EnrollPrefix)
	secret, pin, found := strings.Cut(rest, ".")
	if !ok || !found || secret == "" || len(pin) != 64 {
		return "", "", errors.New("not an ADE node token (ade_node_….<pin>)")
	}
	if _, err := hex.DecodeString(pin); err != nil {
		return "", "", errors.New("the token's hub pin is not hex")
	}
	return secret, pin, nil
}

// Call is an RPC from the hub to a node.
type Call struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	// TimeoutMS is the caller's deadline (0: none).
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

// Result answers a Call.
type Result struct {
	ID    uint64          `json:"id"`
	Value json.RawMessage `json:"value,omitempty"`
	Error string          `json:"error,omitempty"`
	// Kind is the apperr kind of Error (not_found, invalid, conflict; '' = other).
	Kind string `json:"kind,omitempty"`
}

// StreamReq asks the node to dial StreamPath?id=ID and serve the stream Kind on that connection.
type StreamReq struct {
	ID     string          `json:"id"`
	Kind   string          `json:"kind"`
	Params json.RawMessage `json:"params,omitempty"`
}
