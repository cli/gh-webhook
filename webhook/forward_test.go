package webhook

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestForwardSocketClose(t *testing.T) {
	for _, tc := range []struct {
		name        string
		disconnects int
		closeCode   int
		connections int
		wantError   int
	}{
		{"normal close", 0, websocket.CloseNormalClosure, 1, 0},
		{"reconnect and deliver", 1, websocket.CloseNormalClosure, 2, 0},
		{"policy violation", 0, websocket.ClosePolicyViolation, 1, websocket.ClosePolicyViolation},
		{"retry limit", 3, 0, 3, websocket.CloseAbnormalClosure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var connections atomic.Int32
			const payload = `{"action":"completed"}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/hook" || r.Header.Get("Authorization") != "test-token" {
					t.Error("unexpected hook or credentials")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var upgrader websocket.Upgrader
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if int(connections.Add(1)) <= tc.disconnects {
					// Close the transport without a close frame to produce a real 1006.
					return
				}
				if tc.closeCode == websocket.CloseNormalClosure {
					if err := conn.WriteJSON(wsEventReceived{Body: []byte(payload)}); err != nil {
						t.Error(err)
						return
					}
					var ack httpEventForward
					conn.SetReadDeadline(time.Now().Add(5 * time.Second))
					if err := conn.ReadJSON(&ack); err != nil || ack.Status != http.StatusOK {
						t.Errorf("forward acknowledgment: status %d, err %v", ack.Status, err)
						return
					}
				}
				if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(tc.closeCode, "")); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()

			var out bytes.Buffer
			activations := 0
			err := runFwd(&out, "", "test-token", "ws"+strings.TrimPrefix(server.URL, "http")+"/hook", func() error {
				activations++
				return nil
			})
			if tc.wantError == 0 {
				if err != nil || out.String() != payload+"\n" {
					t.Fatalf("got output %q, error %v", out.String(), err)
				}
			} else {
				var closeErr *websocket.CloseError
				if !errors.As(err, &closeErr) || closeErr.Code != tc.wantError || out.Len() != 0 {
					t.Fatalf("expected close %d and empty output, got %v, %q", tc.wantError, err, out.String())
				}
			}
			if got := int(connections.Load()); got != tc.connections || activations != tc.connections {
				t.Fatalf("connections %d, activations %d, want %d of each", got, activations, tc.connections)
			}
		})
	}
}
