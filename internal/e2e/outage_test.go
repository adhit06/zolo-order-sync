package e2e_test

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// flakyDB forwards connections to Postgres and can be cut off.
type flakyDB struct {
	target string
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
}

// behindFlakyDB returns the database URL that leads through the proxy.
func behindFlakyDB(t *testing.T, dbURL string) (*flakyDB, string) {
	t.Helper()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &flakyDB{target: u.Host}
	t.Cleanup(func() { listener.Close(); f.set(true) })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			f.forward(client)
		}
	}()
	u.Host = listener.Addr().String()
	return f, u.String()
}

func (f *flakyDB) forward(client net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		client.Close()
		return
	}
	server, err := net.Dial("tcp", f.target)
	if err != nil {
		client.Close()
		return
	}
	f.conns = append(f.conns, client, server)
	go func() { io.Copy(server, client); server.Close() }()
	go func() { io.Copy(client, server); client.Close() }()
}

func (f *flakyDB) set(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
	if down {
		for _, c := range f.conns {
			c.Close()
		}
		f.conns = nil
	}
}

// The database goes away while the ERP is booking the order, and comes back a
// few seconds later. The worker knows the order is booked: it must hold on to
// that until it can write it down, not let the order be sent again.
func TestDatabaseOutageDoesNotResendABookedOrder(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"slow","delay_ms":1000}`)
	db, dbURL := behindFlakyDB(t, s.dbURL)
	w := s.startWorker("DATABASE_URL=" + dbURL)
	s.order("booked")
	s.eventually("the call in flight", func() bool { return len(s.requests("booked")) == 1 })

	db.set(true)
	time.Sleep(4 * time.Second) // the ERP answers in the middle of this
	if got := s.status("booked"); got != "in_flight" {
		t.Fatalf("order is %s: the outage did not hit the result", got)
	}
	db.set(false)

	s.waitStatus("booked", "succeeded")
	if n := len(s.requests("booked")); n != 1 {
		t.Errorf("ERP received %d requests", n)
	}
	if !strings.Contains(w.logs.String(), "order synced") {
		t.Error("the worker never reported success")
	}
}
