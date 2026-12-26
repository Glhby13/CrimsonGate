package plugin

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
)

// TestConnectGivesUpOnSilentServer covers a peer that accepts TCP and then never
// answers. database/sql opens pool connections with a context that has no
// deadline, so the connector itself must bound the handshake; otherwise every
// pool slot can stay occupied until the plugin restarts.
func TestConnectGivesUpOnSilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c); _ = c.Close() }()
		}
	}()
	host, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(p)

	for _, mode := range []string{"disable", "tcps", "tcps-skip-verify"} {
		t.Run(mode, func(t *testing.T) {
			c, err := connector(&models.PluginSettings{Host: host, Port: port, ConnectionType: "serviceName", ServiceName: "X", User: "u", TLSMode: mode, QueryTimeoutSeconds: 1, Secrets: models.SecretPluginSettings{Password: "p"}})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				conn, err := c.Connect(context.Background())
				if conn != nil {
					_ = conn.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("connect to a silent server succeeded")
				}
				if msg := safeError(err); msg != "query timeout exceeded (deadline exceeded)" {
					t.Logf("error shown to user: %s", msg)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("connect still blocked 5s after a 1s timeout")
			}
		})
	}
}
