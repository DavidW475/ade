package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/DavidW475/ade/internal/apperr"
)

// streamTimeout is how long the hub waits for the node to dial a stream it asked for.
const streamTimeout = 30 * time.Second

// conn returns the node's current connection.
func (h *Hub) conn(nodeID string) (*nodeConn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	nc := h.conns[nodeID]
	if nc == nil {
		return nil, ErrNodeOffline
	}
	return nc, nil
}

func (nc *nodeConn) send(ctx context.Context, m Message) error {
	nc.wmu.Lock()
	defer nc.wmu.Unlock()
	return writeMsg(ctx, nc.ws, m)
}

// Call runs method on the node with params and decodes its answer into result (nil: ignore).
// Errors of the node keep their apperr kind; ErrNodeOffline if the node isn't connected or the
// connection ends during the call.
func (h *Hub) Call(ctx context.Context, nodeID, method string, params, result any) error {
	nc, err := h.conn(nodeID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan *Result, 1)
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	nc.pending[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(nc.pending, id)
		h.mu.Unlock()
	}()
	call := &Call{ID: id, Method: method, Params: raw}
	if dl, ok := ctx.Deadline(); ok {
		call.TimeoutMS = max(time.Until(dl).Milliseconds(), 1)
	}
	if err := nc.send(ctx, Message{Type: "call", Call: call}); err != nil {
		return fmt.Errorf("%w: %w", ErrNodeOffline, err)
	}
	select {
	case r := <-ch:
		if err := resultError(r); err != nil {
			return err
		}
		if result != nil && len(r.Value) > 0 {
			return json.Unmarshal(r.Value, result)
		}
		return nil
	case <-nc.done:
		return ErrNodeOffline
	case <-ctx.Done():
		return ctx.Err()
	}
}

// pendingStream waits for the node to dial a stream.
type pendingStream struct {
	nodeID string
	ch     chan net.Conn
}

// streamConn is the hub's end of a stream; Close ends the node's connection handler.
type streamConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (s *streamConn) Close() error {
	err := s.Conn.Close()
	s.once.Do(func() { close(s.done) })
	return err
}

// OpenStream asks the node to serve a byte stream of kind (with params) on a new connection it
// dials back, and returns the hub's end. The caller closes it.
func (h *Hub) OpenStream(ctx context.Context, nodeID, kind string, params any) (net.Conn, error) {
	nc, err := h.conn(nodeID)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	sid := hashSecret(string(randomBytes(16)))[:32]
	ps := &pendingStream{nodeID: nodeID, ch: make(chan net.Conn, 1)}
	h.mu.Lock()
	h.streams[sid] = ps
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.streams, sid)
		h.mu.Unlock()
	}()
	if err := nc.send(ctx, Message{Type: "stream", Stream: &StreamReq{ID: sid, Kind: kind, Params: raw}}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNodeOffline, err)
	}
	t := time.NewTimer(streamTimeout)
	defer t.Stop()
	select {
	case c := <-ps.ch:
		return c, nil
	case <-nc.done:
		return nil, ErrNodeOffline
	case <-t.C:
		return nil, apperr.Conflict("node %s didn't open the %s stream", nodeID, kind)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// handleStream takes the connection a node dialed for a stream the hub asked for. Only the
// node the stream was asked of can take it.
func (h *Hub) handleStream(w http.ResponseWriter, r *http.Request) {
	n, err := h.authenticate(r.Context(), r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "node not authorized: "+err.Error())
		return
	}
	sid := r.URL.Query().Get("id")
	h.mu.Lock()
	ps := h.streams[sid]
	if ps != nil && ps.nodeID == n.ID {
		delete(h.streams, sid)
	} else {
		ps = nil
	}
	h.mu.Unlock()
	if ps == nil {
		writeErr(w, http.StatusNotFound, "unknown stream")
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	c.SetReadLimit(-1)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sc := &streamConn{Conn: websocket.NetConn(ctx, c, websocket.MessageBinary), done: make(chan struct{})}
	select {
	case ps.ch <- sc:
	default:
		_ = c.CloseNow() // nobody waits any more
		return
	}
	// The handler keeps the connection until the hub's side closes it or it breaks.
	select {
	case <-sc.done:
	case <-ctx.Done():
	}
}
