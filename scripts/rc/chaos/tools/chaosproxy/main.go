// chaosproxy is the resilience harness's network: every p2p link of a
// chaos devnet (scripts/rc/chaos) is a TCP connection through this proxy,
// which can delay it, add jitter, emulate packet loss, hold it (a link
// that is up but passes nothing) or cut it, while the devnet runs.
//
// It stands in for `tc netem`, which needs a kernel module and network
// namespaces a container usually doesn't give. A userspace proxy can't
// drop packets inside a TCP stream, so loss is modelled as TCP shows it to
// the application: a lost segment arrives one retransmission timeout
// late, and everything behind it waits (head-of-line blocking).
//
//	chaosproxy -control 127.0.0.1:28999 -link 'a>b=127.0.0.1:28001>127.0.0.1:27016' ...
//
// A link "a>b" means node a dials node b: a's persistent_peers names the
// link's listen address, and the proxy dials b's real p2p address. A fault
// applies to both directions of the link.
//
// Control (HTTP, GET or POST):
//
//	/set?link=a>b&delay=200&jitter=50&loss=2&rto=200   set a link's fault
//	/set?node=a&hold=1                                 every link touching a
//	/set?all=1&delay=0&jitter=0&loss=0&hold=0&down=0   every link
//	/reset                                             clear every fault
//	/stats                                             JSON: links, faults, bytes, connections
//
// delay, jitter and rto are milliseconds; loss is a percentage; hold=1
// keeps connections open and passes nothing until hold=0 (then delivers
// what queued, in order); down=1 closes the link's connections and refuses
// new ones.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type fault struct {
	DelayMs  int     `json:"delay_ms"`
	JitterMs int     `json:"jitter_ms"`
	LossPct  float64 `json:"loss_pct"`
	RTOMs    int     `json:"rto_ms"`
	Hold     bool    `json:"hold"`
	Down     bool    `json:"down"`
}

type link struct {
	Name   string `json:"name"`
	A, B   string `json:"-"`
	Listen string `json:"listen"`
	Target string `json:"target"`

	mu    sync.Mutex
	f     fault
	conns map[net.Conn]struct{}

	bytesAB, bytesBA atomic.Int64
	accepted         atomic.Int64
}

func (l *link) fault() fault {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f
}

func (l *link) track(c net.Conn, add bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if add {
		l.conns[c] = struct{}{}
	} else {
		delete(l.conns, c)
	}
}

func (l *link) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.conns {
		_ = c.Close()
	}
}

type chunk struct {
	data []byte
	at   time.Time
}

// pump copies src to dst under the link's fault. A reader stamps each
// chunk with its delivery time; a writer delivers in order, never before
// that time and never while the link is held.
func (l *link) pump(dst, src net.Conn, counter *atomic.Int64, rng *rand.Rand) {
	q := make(chan chunk, 256) // bounded: a held link pushes back on the sender, as TCP would
	done := make(chan struct{})
	go func() {
		defer close(done)
		for c := range q {
			if d := time.Until(c.at); d > 0 {
				time.Sleep(d)
			}
			for l.fault().Hold {
				time.Sleep(20 * time.Millisecond)
			}
			if _, err := dst.Write(c.data); err != nil {
				for range q { // drain so the reader can finish
				}
				return
			}
			counter.Add(int64(len(c.data)))
		}
	}()
	var last time.Time
	buf := make([]byte, 16<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			f := l.fault()
			d := time.Duration(f.DelayMs) * time.Millisecond
			if f.JitterMs > 0 {
				d += time.Duration(rng.Int63n(int64(f.JitterMs)+1)) * time.Millisecond
			}
			if f.LossPct > 0 {
				rto := time.Duration(f.RTOMs) * time.Millisecond
				if rto <= 0 {
					rto = 200 * time.Millisecond
				}
				// Each loss costs one retransmission timeout, doubling
				// while the retransmission is lost too.
				for rng.Float64()*100 < f.LossPct && rto < 60*time.Second {
					d += rto
					rto *= 2
				}
			}
			at := time.Now().Add(d)
			if at.Before(last) { // in order: nothing overtakes a delayed chunk
				at = last
			}
			last = at
			q <- chunk{data: append([]byte(nil), buf[:n]...), at: at}
		}
		if err != nil {
			break
		}
	}
	close(q)
	<-done
}

func (l *link) serve() {
	ln, err := net.Listen("tcp", l.Listen)
	if err != nil {
		log.Fatalf("link %s: %v", l.Name, err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		if l.fault().Down {
			_ = c.Close()
			continue
		}
		l.accepted.Add(1)
		go func() {
			t, err := net.DialTimeout("tcp", l.Target, 3*time.Second)
			if err != nil {
				_ = c.Close()
				return
			}
			l.track(c, true)
			l.track(t, true)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				l.pump(t, c, &l.bytesAB, rand.New(rand.NewSource(time.Now().UnixNano())))
				_ = t.Close()
				_ = c.Close()
			}()
			go func() {
				defer wg.Done()
				l.pump(c, t, &l.bytesBA, rand.New(rand.NewSource(time.Now().UnixNano()+1)))
				_ = c.Close()
				_ = t.Close()
			}()
			wg.Wait()
			l.track(c, false)
			l.track(t, false)
		}()
	}
}

type linkFlags []string

func (f *linkFlags) String() string     { return strings.Join(*f, " ") }
func (f *linkFlags) Set(s string) error { *f = append(*f, s); return nil }

func main() {
	control := flag.String("control", "127.0.0.1:28999", "address of the control HTTP server")
	var specs linkFlags
	flag.Var(&specs, "link", "a link: 'a>b=listen>target' (repeat)")
	flag.Parse()

	links := map[string]*link{}
	for _, s := range specs {
		name, addrs, ok := strings.Cut(s, "=")
		a, b, ok2 := strings.Cut(name, ">")
		listen, target, ok3 := strings.Cut(addrs, ">")
		if !ok || !ok2 || !ok3 {
			log.Fatalf("bad -link %q: want 'a>b=listen>target'", s)
		}
		l := &link{Name: name, A: a, B: b, Listen: listen, Target: target, conns: map[net.Conn]struct{}{}}
		links[name] = l
		go l.serve()
	}

	sel := func(r *http.Request) []*link {
		q := r.URL.Query()
		var out []*link
		for _, l := range links {
			switch {
			case q.Get("all") == "1":
				out = append(out, l)
			case q.Get("link") != "" && q.Get("link") == l.Name:
				out = append(out, l)
			case q.Get("node") != "" && (q.Get("node") == l.A || q.Get("node") == l.B):
				// between=x narrows node=a to the links between a and x.
				if x := q.Get("between"); x == "" || x == l.A || x == l.B {
					out = append(out, l)
				}
			}
		}
		return out
	}
	http.HandleFunc("/set", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ls := sel(r)
		for _, l := range ls {
			l.mu.Lock()
			if v := q.Get("delay"); v != "" {
				l.f.DelayMs, _ = strconv.Atoi(v)
			}
			if v := q.Get("jitter"); v != "" {
				l.f.JitterMs, _ = strconv.Atoi(v)
			}
			if v := q.Get("loss"); v != "" {
				l.f.LossPct, _ = strconv.ParseFloat(v, 64)
			}
			if v := q.Get("rto"); v != "" {
				l.f.RTOMs, _ = strconv.Atoi(v)
			}
			if v := q.Get("hold"); v != "" {
				l.f.Hold = v == "1"
			}
			if v := q.Get("down"); v != "" {
				l.f.Down = v == "1"
			}
			down := l.f.Down
			l.mu.Unlock()
			if down {
				l.closeAll()
			}
		}
		fmt.Fprintf(w, "%d link(s) set\n", len(ls))
	})
	http.HandleFunc("/reset", func(w http.ResponseWriter, r *http.Request) {
		for _, l := range links {
			l.mu.Lock()
			l.f = fault{}
			l.mu.Unlock()
		}
		io.WriteString(w, "reset\n")
	})
	http.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		type row struct {
			Name     string `json:"name"`
			Listen   string `json:"listen"`
			Target   string `json:"target"`
			Fault    fault  `json:"fault"`
			Conns    int    `json:"open_connections"`
			Accepted int64  `json:"accepted"`
			BytesAB  int64  `json:"bytes_a_to_b"`
			BytesBA  int64  `json:"bytes_b_to_a"`
		}
		var rows []row
		for _, l := range links {
			l.mu.Lock()
			rows = append(rows, row{l.Name, l.Listen, l.Target, l.f, len(l.conns) / 2, l.accepted.Load(), l.bytesAB.Load(), l.bytesBA.Load()})
			l.mu.Unlock()
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		_ = json.NewEncoder(w).Encode(rows)
	})
	log.Printf("chaosproxy: %d links, control on %s", len(links), *control)
	log.Fatal(http.ListenAndServe(*control, nil))
}
