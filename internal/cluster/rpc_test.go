package cluster

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

// startNode enrolls a node with handlers and runs it until the test ends.
func startNode(t *testing.T, e *hubEnv, name string, handlers map[string]Handler, streams map[string]StreamHandler) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Enroll(ctx, dir, e.srv.URL, e.token(name), "")
	if err != nil {
		t.Fatal(err)
	}
	nctx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go func() {
		_ = RunNode(nctx, ClientOptions{Dir: dir, Capabilities: caps, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Backoff: 20 * time.Millisecond, Handlers: handlers, Streams: streams})
	}()
	waitUntil(t, "node online", func() bool { v, err := e.hub.Get(ctx, name); return err == nil && v.Online })
	return st.NodeID
}

func TestCalls(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	id := startNode(t, e, "worker", map[string]Handler{
		"echo": func(_ context.Context, p json.RawMessage) (any, error) {
			var in struct{ Text string }
			if err := json.Unmarshal(p, &in); err != nil {
				return nil, err
			}
			return map[string]string{"text": strings.ToUpper(in.Text)}, nil
		},
		"missing": func(context.Context, json.RawMessage) (any, error) {
			return nil, apperr.NotFound("workspace w1 not found")
		},
		"slow": func(ctx context.Context, _ json.RawMessage) (any, error) {
			<-ctx.Done() // the hub's deadline travels with the call
			return nil, ctx.Err()
		},
	}, nil)

	var out struct{ Text string }
	if err := e.hub.Call(ctx, id, "echo", map[string]string{"text": "hi"}, &out); err != nil || out.Text != "HI" {
		t.Fatalf("echo: %+v, %v", out, err)
	}
	// Many calls at the same time get their own answers.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var o struct{ Text string }
			want := fmt.Sprintf("N%d", i)
			if err := e.hub.Call(ctx, id, "echo", map[string]string{"text": strings.ToLower(want)}, &o); err != nil || o.Text != want {
				t.Errorf("call %d: %+v, %v", i, o, err)
			}
		}()
	}
	wg.Wait()
	if err := e.hub.Call(ctx, id, "missing", nil, nil); !errors.Is(err, apperr.ErrNotFound) || !strings.Contains(err.Error(), "w1") {
		t.Errorf("error kind lost: %v", err)
	}
	if err := e.hub.Call(ctx, id, "nope", nil, nil); !errors.Is(err, apperr.ErrInvalid) {
		t.Errorf("unknown method: %v", err)
	}
	tctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := e.hub.Call(tctx, id, "slow", nil, nil); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("slow call: %v after %s", err, time.Since(start))
	}
	if err := e.hub.Call(ctx, "unknown-node", "echo", nil, nil); !errors.Is(err, ErrNodeOffline) {
		t.Errorf("offline node: %v", err)
	}
}

func TestCallEndsWhenTheNodeGoesAway(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	release := make(chan struct{})
	defer close(release)
	id := startNode(t, e, "worker", map[string]Handler{
		"block": func(context.Context, json.RawMessage) (any, error) { <-release; return nil, nil },
	}, nil)
	errc := make(chan error, 1)
	go func() { errc <- e.hub.Call(ctx, id, "block", nil, nil) }()
	time.Sleep(50 * time.Millisecond)
	if _, err := e.hub.Revoke(ctx, "worker"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrNodeOffline) {
			t.Errorf("call after the node went away: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("call hangs after the node went away")
	}
}

func TestStreams(t *testing.T) {
	e := newHubEnv(t)
	ctx := context.Background()
	id := startNode(t, e, "worker", nil, map[string]StreamHandler{
		// Upper-cases every line until the hub closes the stream.
		"upper": func(_ context.Context, p json.RawMessage, c net.Conn) error {
			var in struct{ Prefix string }
			_ = json.Unmarshal(p, &in)
			sc := bufio.NewScanner(c)
			sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
			for sc.Scan() {
				if _, err := fmt.Fprintf(c, "%s%s\n", in.Prefix, strings.ToUpper(sc.Text())); err != nil {
					return err
				}
			}
			return sc.Err()
		},
	})
	c, err := e.hub.OpenStream(ctx, id, "upper", map[string]string{"prefix": "> "})
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	for _, w := range []string{"one", "two", strings.Repeat("x", 100_000)} {
		if _, err := fmt.Fprintln(c, w); err != nil {
			t.Fatal(err)
		}
		line, err := r.ReadString('\n')
		if err != nil || line != "> "+strings.ToUpper(w)+"\n" {
			t.Fatalf("stream answer %.40q, %v", line, err)
		}
	}
	_ = c.Close()
	// Two streams at once are independent.
	a, err := e.hub.OpenStream(ctx, id, "upper", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.hub.OpenStream(ctx, id, "upper", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintln(b, "b")
	_, _ = fmt.Fprintln(a, "a")
	if l, _ := bufio.NewReader(a).ReadString('\n'); l != "A\n" {
		t.Errorf("stream a: %q", l)
	}
	if l, _ := bufio.NewReader(b).ReadString('\n'); l != "B\n" {
		t.Errorf("stream b: %q", l)
	}
	_ = a.Close()
	_ = b.Close()
	// A stream the node doesn't know: the hub gives up after its timeout, here the context's.
	tctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := e.hub.OpenStream(tctx, id, "nope", nil); err == nil {
		t.Error("unknown stream kind opened")
	}
}
