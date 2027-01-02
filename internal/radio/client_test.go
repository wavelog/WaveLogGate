package radio

import (
	"bufio"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"waveloggate/internal/config"
)

// rigctld is a fake rigctld on a loopback port.
type rigctld struct {
	ln net.Listener

	mu    sync.Mutex
	conns []net.Conn
	open  int      // connections the client has not closed yet
	log   []string // "<connection number> <command>"
	sub   bool     // selected VFO; rig state, shared by all connections
	sat   bool

	// hook may take over a command. ok=false falls through to the defaults.
	// An empty reply sends nothing; "close" hangs up.
	hook func(cmd string) (reply string, ok bool)
}

func newRigctld(t *testing.T) *rigctld {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &rigctld{ln: ln}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			r.mu.Lock()
			r.conns = append(r.conns, conn)
			r.open++
			n := len(r.conns)
			r.mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.serve(conn, n)
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		r.hangUp()
		wg.Wait()
	})
	return r
}

func (r *rigctld) serve(conn net.Conn, n int) {
	defer func() {
		conn.Close()
		r.mu.Lock()
		r.open--
		r.mu.Unlock()
	}()
	in := bufio.NewScanner(conn)
	for in.Scan() {
		cmd := in.Text()
		r.mu.Lock()
		r.log = append(r.log, string(rune('0'+n%10))+" "+cmd)
		hook := r.hook
		r.mu.Unlock()

		reply, ok := "", false
		if hook != nil {
			reply, ok = hook(cmd)
		}
		if !ok {
			reply = r.reply(cmd)
		}
		if reply == "close" {
			return
		}
		if _, err := conn.Write([]byte(reply)); err != nil {
			return
		}
	}
}

func (r *rigctld) reply(cmd string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch name, _, _ := strings.Cut(cmd, " "); name {
	case "f":
		if r.sub {
			return "145900000\n"
		}
		return "14074000\n"
	case "m", "x":
		return "USB\n2400\n"
	case "s":
		return "1\nVFOB\n"
	case "i":
		return "14080000\n"
	case "u":
		if r.sat {
			return "1\n"
		}
		return "0\n"
	case "l":
		return "0.5\n"
	case `\power2mW`:
		return "50000\n"
	case "V":
		r.sub = cmd == "V Sub"
		return "RPRT 0\n"
	case "M":
		if cmd == "M ? 0" {
			return "USB LSB CW\nRPRT 0\n"
		}
		return "RPRT 0\n"
	default:
		return "RPRT 0\n"
	}
}

func (r *rigctld) setHook(h func(string) (string, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hook = h
}

// hangUp closes every connection from the server side, as a restart would.
func (r *rigctld) hangUp() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		c.Close()
	}
}

func (r *rigctld) accepted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

func (r *rigctld) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

func (r *rigctld) count(cmd string) (n int) {
	for _, line := range r.commands() {
		if line[2:] == cmd {
			n++
		}
	}
	return n
}

// waitFor polls cond, since the server sees writes and closes asynchronously.
func (r *rigctld) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; commands: %q", what, r.commands())
		}
	}
}

func (r *rigctld) client(t *testing.T) *HamlibClient {
	t.Helper()
	host, port, err := net.SplitHostPort(r.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := NewHamlib(host, port, true, 0)
	t.Cleanup(func() { c.Close() })
	return c
}

var wantStatus = RigStatus{FreqA: 14074000, FreqB: 14080000, Mode: "USB", ModeB: "USB", Power: 50, Split: true}

func checkStatus(t *testing.T, c *HamlibClient) {
	t.Helper()
	got, err := c.GetStatus()
	if err != nil {
		t.Errorf("GetStatus: %v", err)
	} else if got != wantStatus {
		t.Errorf("GetStatus = %+v, want %+v", got, wantStatus)
	}
}

// TestHamlibReusesConnection: every command, reads and sets alike, shares one
// connection, and multi-line replies stay in step.
func TestHamlibReusesConnection(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	for range 3 {
		checkStatus(t, c)
		modes, err := c.GetModes()
		if err != nil || !slices.Equal(modes, []string{"USB", "LSB", "CW"}) {
			t.Errorf("GetModes = %v, %v", modes, err)
		}
		if err := c.SetFreqMode(14074000, "USB"); err != nil {
			t.Errorf("SetFreqMode: %v", err)
		}
	}
	checkStatus(t, c)
	if n := r.accepted(); n != 1 {
		t.Errorf("connections = %d, want 1", n)
	}
}

// TestHamlibReconnects: after rigctld hangs up, both a read and a set go through
// on a new connection, and the set arrives exactly once.
func TestHamlibReconnects(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	checkStatus(t, c)

	r.hangUp()
	checkStatus(t, c)

	r.hangUp()
	if err := c.SetFreqMode(7074000, ""); err != nil {
		t.Fatalf("SetFreqMode: %v", err)
	}
	if n := r.count("F 7074000"); n != 1 {
		t.Errorf("F sent %d times, want 1", n)
	}
	if n := r.accepted(); n != 3 {
		t.Errorf("connections = %d, want 3", n)
	}
}

// TestHamlibRetry: a connection that dies under a command is retried for a read
// but never for a set, which may already have reached the radio.
func TestHamlibRetry(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	checkStatus(t, c)

	dropped := false
	r.setHook(func(cmd string) (string, bool) {
		if cmd == "f" && !dropped {
			dropped = true
			return "close", true
		}
		return "", false
	})
	checkStatus(t, c)

	for _, set := range []struct {
		cmd  string
		call func() error
	}{
		{"I 14080000", func() error { return c.SetTxFreq(14080000) }},
		{"F 7074000", func() error { return c.SetFreqMode(7074000, "USB") }},
	} {
		r.setHook(func(cmd string) (string, bool) { return "close", cmd == set.cmd })
		if err := set.call(); err == nil {
			t.Errorf("%s: want an error", set.cmd)
		}
		r.setHook(nil)
		checkStatus(t, c)
		if n := r.count(set.cmd); n != 1 {
			t.Errorf("%s sent %d times, want 1", set.cmd, n)
		}
	}
	if n := r.count("M USB -1"); n != 0 {
		t.Errorf("M sent %d times after F failed, want 0", n)
	}
}

// TestHamlibLateReply: a reply that arrives after the deadline must not be taken
// as the answer to the next command. A timeout is not retried.
func TestHamlibLateReply(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	checkStatus(t, c)

	late := make(chan struct{})
	r.setHook(func(cmd string) (string, bool) {
		if cmd != "f" || r.count("f") != 2 {
			return "", false
		}
		<-late
		return "999\n", true
	})
	if _, err := c.GetStatus(); err == nil {
		t.Fatal("GetStatus: want a timeout")
	}
	if n := r.count("f"); n != 2 {
		t.Errorf("f sent %d times, want 2", n)
	}
	close(late)
	checkStatus(t, c)
}

// TestHamlibLeftoverData: surplus reply lines drop the connection.
func TestHamlibLeftoverData(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	r.setHook(func(cmd string) (string, bool) { return "14074000\n999\n", cmd == "f" })
	checkStatus(t, c)
	r.setHook(nil)
	checkStatus(t, c)
}

// TestHamlibConcurrent: replies never cross between goroutines, and nothing
// reads the rig while a SAT mode VFO swap has the Sub band selected.
func TestHamlibConcurrent(t *testing.T) {
	r := newRigctld(t)
	r.sat = true
	c := r.client(t)
	c.subFreqTTL = 0 // swap VFOs on every status read

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				s, err := c.GetStatus()
				if err != nil || s.FreqA != 14074000 || s.FreqB != 145900000 || s.Mode != "USB" {
					t.Errorf("GetStatus = %+v, %v", s, err)
				}
				if modes, err := c.GetModes(); err != nil || len(modes) != 3 {
					t.Errorf("GetModes = %v, %v", modes, err)
				}
				if err := c.SetTxFreq(145900000); err != nil {
					t.Errorf("SetTxFreq: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	if n := r.accepted(); n != 1 {
		t.Errorf("connections = %d, want 1", n)
	}
}

// TestHamlibRestoresMainVFO: a VFO swap that breaks off still selects Main, and
// does not go on to set a frequency on whatever VFO is selected.
func TestHamlibRestoresMainVFO(t *testing.T) {
	for _, failing := range []string{"V Sub", "F 145900000"} {
		t.Run(failing, func(t *testing.T) {
			r := newRigctld(t)
			r.sat = true
			c := r.client(t)
			r.setHook(func(cmd string) (string, bool) { return "close", cmd == failing })
			if err := c.SetTxFreq(145900000); err == nil {
				t.Error("SetTxFreq: want an error")
			}
			r.waitFor(t, "V Main on a new connection", func() bool {
				return slices.Contains(r.commands(), "2 V Main")
			})
			if failing == "V Sub" && r.count("F 145900000") != 0 {
				t.Error("F sent although V Sub failed")
			}
		})
	}
}

// TestHamlibClose: Close releases the socket and the client never redials.
func TestHamlibClose(t *testing.T) {
	r := newRigctld(t)
	c := r.client(t)
	checkStatus(t, c)
	c.Close()
	c.Close()
	r.waitFor(t, "the connection to close", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.open == 0
	})
	if _, err := c.GetStatus(); err == nil {
		t.Error("GetStatus after Close: want an error")
	}
	if err := c.SetFreqMode(7074000, "USB"); err == nil {
		t.Error("SetFreqMode after Close: want an error")
	}
	if n := r.accepted(); n != 1 {
		t.Errorf("connections = %d, want 1", n)
	}
}

// TestPollerClosesClient: a settings change and Stop release the connection.
func TestPollerClosesClient(t *testing.T) {
	r := newRigctld(t)
	first, second := r.client(t), r.client(t)

	p := NewPoller(&config.Profile{}, nil, nil)
	p.client = first
	checkStatus(t, first)
	p.UpdateConfig(&config.Profile{})
	if !first.isClosed() {
		t.Error("UpdateConfig left the old client open")
	}

	p.client = second
	checkStatus(t, second)
	p.Stop()
	if !second.isClosed() {
		t.Error("Stop left the client open")
	}
}
