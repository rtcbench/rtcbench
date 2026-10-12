package internal

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClientReusesConnections(t *testing.T) {
	for _, path := range []string{"/info", "/session", "/1?maxev=5"} {
		t.Run(path, func(t *testing.T) {
			var connections atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := `{}`
				if r.URL.Query().Has("maxev") {
					body = `[]`
				}
				fmt.Fprint(w, body+strings.Repeat(" ", 16384))
			}))
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			server.Start()
			defer server.Close()
			client := NewClient(server.Client(), server.URL)
			for range 2 {
				var err error
				switch path {
				case "/info":
					_, err = client.getJSON(path)
				case "/session":
					_, err = client.postJSON(path, nil)
				default:
					_, err = client.LongPoll(context.Background(), 1)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if got := connections.Load(); got != 1 {
				t.Fatalf("opened %d connections, want 1", got)
			}
		})
	}
}
