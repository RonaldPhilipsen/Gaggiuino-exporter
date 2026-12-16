package gaggiuino

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestWsURL(t *testing.T) {
	cases := map[string]string{
		"http://gaggiuino.local":  "ws://gaggiuino.local/ws",
		"https://192.168.1.5":     "wss://192.168.1.5/ws",
		"http://gaggiuino.local/": "ws://gaggiuino.local/ws",
	}

	for in, want := range cases {
		got, err := wsURL(in)
		if err != nil {
			t.Fatalf("wsURL(%q) returned error: %v", in, err)
		}
		if got != want {
			t.Fatalf("wsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func encodeEnvelope(t *testing.T, action string, data []byte) []byte {
	t.Helper()
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, action)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, data)
	return b
}

func TestDecodeEnvelope(t *testing.T) {
	var payload []byte
	payload = protowire.AppendTag(payload, 4, protowire.Fixed32Type)
	payload = protowire.AppendFixed32(payload, 0x42280000) // 42.0f

	raw := encodeEnvelope(t, "d_sensor_snap", payload)

	action, data, err := decodeEnvelope(raw)
	if err != nil {
		t.Fatalf("decodeEnvelope returned error: %v", err)
	}
	if action != "d_sensor_snap" {
		t.Fatalf("expected action %q, got %q", "d_sensor_snap", action)
	}

	fields := parseProtoFields(data)
	f, ok := fields[4]
	if !ok {
		t.Fatalf("expected field 4 to be present")
	}
	if got := f.asFloat32(); got != 42.0 {
		t.Fatalf("expected temperature 42.0, got %v", got)
	}
}

func TestWsClientApplySensorSnapshot(t *testing.T) {
	var payload []byte
	payload = protowire.AppendTag(payload, 4, protowire.Fixed32Type)
	payload = protowire.AppendFixed32(payload, 0x42280000) // 42.0f
	payload = protowire.AppendTag(payload, 10, protowire.VarintType)
	payload = protowire.AppendVarint(payload, 7)
	payload = protowire.AppendTag(payload, 12, protowire.VarintType)
	payload = protowire.AppendVarint(payload, 1)

	c := newWSClient("http://gaggiuino.local")
	c.applySensorSnapshot(payload)

	st, ok := c.snapshot()
	if !ok {
		t.Fatalf("expected snapshot to be present")
	}
	if st.Temperature != 42.0 {
		t.Fatalf("expected temperature 42.0, got %v", st.Temperature)
	}
	if st.WaterLevel != 7 {
		t.Fatalf("expected water level 7, got %v", st.WaterLevel)
	}
	if !st.BrewSwitchState {
		t.Fatalf("expected brew switch state true")
	}
}

// startWSServer serves a single WebSocket endpoint at /ws and returns its ws:// URL.
func startWSServer(t *testing.T, serve func(context.Context, *websocket.Conn)) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(wsPath, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept websocket: %v", err)
			return
		}
		defer conn.CloseNow()
		serve(r.Context(), conn)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	target, err := wsURL(srv.URL)
	if err != nil {
		t.Fatalf("wsURL(%q) returned error: %v", srv.URL, err)
	}
	return target
}

func TestWsClientRunOnceReadsMessages(t *testing.T) {
	var sensor []byte
	sensor = protowire.AppendTag(sensor, 4, protowire.Fixed32Type)
	sensor = protowire.AppendFixed32(sensor, 0x42280000) // 42.0f
	// Unknown padding field that makes the message larger than 32 KiB.
	sensor = protowire.AppendTag(sensor, 100, protowire.BytesType)
	sensor = protowire.AppendBytes(sensor, bytes.Repeat([]byte{1}, 64*1024))
	message := encodeEnvelope(t, "d_sensor_snap", sensor)

	target := startWSServer(t, func(ctx context.Context, conn *websocket.Conn) {
		_ = conn.Write(ctx, websocket.MessageText, []byte("ignored"))
		_ = conn.Write(ctx, websocket.MessageBinary, message)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	})

	c := newWSClient("")
	var connected []bool
	var updates []status
	c.onConnected(func(v bool) { connected = append(connected, v) })
	c.onStateUpdate(func(s status) { updates = append(updates, s) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.runOnce(ctx, target); err == nil {
		t.Fatal("expected an error after the server closed the connection")
	}
	if len(connected) != 1 || !connected[0] {
		t.Fatalf("expected one connected notification, got %v", connected)
	}
	if len(updates) != 1 || updates[0].Temperature != 42.0 {
		t.Fatalf("expected one update with temperature 42.0, got %+v", updates)
	}
}

func TestWsClientRunOnceFailsWithoutUpgrade(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	target, err := wsURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	c := newWSClient("")
	c.onConnected(func(bool) { t.Error("unexpected connection notification") })
	if err := c.runOnce(context.Background(), target); err == nil {
		t.Fatal("expected an error for a non-101 response")
	}
}

func TestWsClientRunOnceStopsOnCancel(t *testing.T) {
	target := startWSServer(t, func(ctx context.Context, conn *websocket.Conn) {
		_, _, _ = conn.Read(ctx) // Stay silent until the client disconnects.
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newWSClient("")
	c.onConnected(func(bool) { cancel() })

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.runOnce(ctx, target)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runOnce did not stop after the context was cancelled")
	}
}
