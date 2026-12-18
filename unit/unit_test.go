package unit

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func start(t *testing.T, token []byte, h map[string]Handler) string {
	t.Helper()
	// Unix socket paths are limited to ~104 bytes: use a short temp dir.
	dir, err := os.MkdirTemp("", "su")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "run", "u.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { (&Server{Token: token, Handlers: h}).Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return path
}

var handlers = map[string]Handler{
	"notes.show": func(_ context.Context, r *Request) (any, error) {
		return map[string]any{"id": r.Params["id"], "sub": r.Principal.Subject}, nil
	},
	"notes.fail": func(context.Context, *Request) (any, error) {
		return nil, &Error{Kind: "resource.not_found", Message: "no note"}
	},
	"notes.bug":  func(context.Context, *Request) (any, error) { return nil, errors.New("db password=hunter2") },
	"notes.boom": func(context.Context, *Request) (any, error) { panic("boom") },
	"notes.slow": func(ctx context.Context, _ *Request) (any, error) { time.Sleep(300 * time.Millisecond); return 1, nil },
}

func TestRoundTripAndErrors(t *testing.T) {
	tok, _ := DecodeToken(NewToken())
	cl := &Client{Path: start(t, tok, handlers), Token: tok}
	defer cl.Close()
	ctx := context.Background()

	r, err := cl.Call(ctx, Request{Op: "notes.show", Params: map[string]string{"id": "n1"}, Principal: &Principal{Subject: "u1"}}, time.Second)
	if err != nil || !r.OK || string(r.Data) != `{"id":"n1","sub":"u1"}` {
		t.Fatalf("%+v %v", r, err)
	}
	for op, kind := range map[string]string{"notes.fail": "resource.not_found", "notes.bug": "system.fault", "notes.boom": "system.fault", "ghost": "resource.not_found"} {
		r, err := cl.Call(ctx, Request{Op: op}, time.Second)
		if err != nil || r.OK || r.Error.Kind != kind {
			t.Errorf("%s: %+v %v", op, r, err)
		}
		if op == "notes.bug" && r.Error.Message != "unit handler failed" {
			t.Error("internal error text leaked to the gateway")
		}
	}
	if _, err := cl.Call(ctx, Request{Op: "notes.slow"}, 50*time.Millisecond); err == nil {
		t.Error("timeout not enforced")
	}
	if r, err := cl.Call(ctx, Request{Op: "notes.show", Principal: &Principal{Subject: "u2"}}, time.Second); err != nil || !r.OK {
		t.Errorf("call after timeout: %v", err)
	}
}

func TestOpsListed(t *testing.T) {
	tok, _ := DecodeToken(NewToken())
	cl := &Client{Path: start(t, tok, handlers), Token: tok}
	ops, err := cl.Ops(context.Background(), time.Second)
	want := []string{"notes.boom", "notes.bug", "notes.fail", "notes.show", "notes.slow"}
	if err != nil || !slices.Equal(ops, want) {
		t.Fatalf("%v %v", ops, err)
	}
	if _, err := (&Client{Path: cl.Path, Token: make([]byte, 32)}).Ops(context.Background(), time.Second); err == nil {
		t.Error("ops answered without the handshake")
	}
}

func TestWrongTokenRefused(t *testing.T) {
	tok, _ := DecodeToken(NewToken())
	other, _ := DecodeToken(NewToken())
	cl := &Client{Path: start(t, tok, handlers), Token: other}
	if _, err := cl.Call(context.Background(), Request{Op: "notes.show"}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Errorf("wrong token: %v", err)
	}
}

func TestOversizedAndMalformedFrames(t *testing.T) {
	tok, _ := DecodeToken(NewToken())
	path := start(t, tok, handlers)
	for name, payload := range map[string][]byte{
		"oversized": binary.BigEndian.AppendUint32(nil, MaxFrame+1),
		"dup keys":  append(binary.BigEndian.AppendUint32(nil, 19), []byte(`{"t":"a","t":"b"}xx`)...),
	} {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		var ch hsMsg
		readFrame(c, &ch)
		c.Write(payload)
		c.SetReadDeadline(time.Now().Add(time.Second))
		var b [1]byte
		if _, err := c.Read(b[:]); err == nil {
			t.Errorf("%s: connection kept open", name)
		}
		c.Close()
	}
}

func TestSocketPermissions(t *testing.T) {
	dir, _ := os.MkdirTemp("", "su")
	defer os.RemoveAll(dir)
	os.Chmod(dir, 0o755)
	if _, err := Listen(filepath.Join(dir, "u.sock")); err == nil {
		t.Error("socket created in a world-readable directory")
	}
	os.Chmod(dir, 0o700)
	l, err := Listen(filepath.Join(dir, "u.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fi, _ := os.Stat(filepath.Join(dir, "u.sock"))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v", fi.Mode().Perm())
	}
}

func TestConcurrentCalls(t *testing.T) {
	tok, _ := DecodeToken(NewToken())
	cl := &Client{Path: start(t, tok, handlers), Token: tok}
	defer cl.Close()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := string(rune('a' + i%26))
			r, err := cl.Call(context.Background(), Request{Op: "notes.show", Params: map[string]string{"id": id}, Principal: &Principal{Subject: "u"}}, time.Second)
			var out map[string]string
			if err != nil || json.Unmarshal(r.Data, &out) != nil || out["id"] != id {
				t.Errorf("call %d: %v %s", i, err, r.Data)
			}
		}()
	}
	wg.Wait()
}
