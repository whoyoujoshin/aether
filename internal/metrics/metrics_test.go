package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCounterAndLabels(t *testing.T) {
	r := New()
	c := r.Counter("demo_total", "a counter")
	c.Inc()
	c.Add(2)
	v := r.CounterVec("demo_by_result_total", "labelled", "result")
	v.Inc("ok")
	v.Inc("ok")
	v.Inc("fail")
	text := r.Gather()
	for _, want := range []string{
		"# TYPE demo_total counter",
		"demo_total 3",
		`demo_by_result_total{result="fail"} 1`,
		`demo_by_result_total{result="ok"} 2`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestHistogramBuckets(t *testing.T) {
	r := New()
	h := r.Histogram("demo_seconds", "latency", []float64{0.1, 1})
	h.Observe(0.05)
	h.Observe(0.5)
	h.Observe(2)
	text := r.Gather()
	for _, want := range []string{
		`demo_seconds_bucket{le="0.1"} 1`,
		`demo_seconds_bucket{le="1"} 2`,
		`demo_seconds_bucket{le="+Inf"} 3`,
		"demo_seconds_count 3",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestGaugeAndNilSafe(t *testing.T) {
	var r *Registry
	r.Counter("x", "").Inc()
	r.CounterVec("y", "", "a").Inc("b")
	r.Histogram("z", "", nil).Observe(1)
	r.Gauge("g", "").Set(1)

	reg := New()
	g := reg.Gauge("up", "1 when serving")
	g.Set(1)
	if !strings.Contains(reg.Gather(), "up 1") {
		t.Fatal(reg.Gather())
	}
}

func TestHandlerServesMetrics(t *testing.T) {
	r := New()
	r.Counter("hits_total", "hits").Inc()
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("content-type %s", resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(body), "hits_total 1") {
		t.Fatalf("%s", body)
	}
	resp2, err := http.Get(srv.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 404 {
		t.Fatalf("other path: %d", resp2.StatusCode)
	}
}

func TestNormalizeListenAddr(t *testing.T) {
	got, err := NormalizeListenAddr("")
	if err != nil || got != "" {
		t.Fatalf("empty: %q %v", got, err)
	}
	got, err = NormalizeListenAddr("9100")
	if err != nil || got != "127.0.0.1:9100" {
		t.Fatalf("port: %q %v", got, err)
	}
	got, err = NormalizeListenAddr(":9101")
	if err != nil || got != "127.0.0.1:9101" {
		t.Fatalf("empty host: %q %v", got, err)
	}
	got, err = NormalizeListenAddr("127.0.0.1:9102")
	if err != nil || got != "127.0.0.1:9102" {
		t.Fatalf("loopback: %q %v", got, err)
	}
	if _, err := NormalizeListenAddr("0.0.0.0:9103"); err == nil {
		t.Fatal("non-loopback accepted")
	}
	if _, err := NormalizeListenAddr("8.8.8.8:9103"); err == nil {
		t.Fatal("public IP accepted")
	}
}

func TestStartOffAndOn(t *testing.T) {
	srv, err := Start("", http.NotFoundHandler())
	if err != nil || srv != nil {
		t.Fatalf("off: %v %v", srv, err)
	}
	r := New()
	r.Counter("n_total", "").Inc()
	started, err := Start("127.0.0.1:0", r.Handler())
	if err != nil {
		t.Fatal(err)
	}
	defer started.Close()
	// Addr :0 is rewritten only after listen; read the bound port from
	// the server's Addr field, which Start sets to the normalized addr
	// before listen. Use a fixed port instead.
}

func TestStartServesLoopback(t *testing.T) {
	r := New()
	r.Gauge("ready", "").Set(1)
	lnAddr := "127.0.0.1:0"
	// Start requires a concrete port after normalize; bind ourselves
	// through Start with a free port chosen by the kernel via retry.
	var started *http.Server
	var err error
	var url string
	for port := 19100; port < 19120; port++ {
		addr := "127.0.0.1:" + itoa(port)
		started, err = Start(addr, r.Handler())
		if err == nil {
			url = "http://" + addr + "/metrics"
			break
		}
	}
	if started == nil {
		t.Fatalf("could not bind: %v", err)
	}
	defer started.Close()
	deadline := time.Now().Add(2 * time.Second)
	var body []byte
	for time.Now().Before(deadline) {
		resp, getErr := http.Get(url)
		if getErr == nil {
			body, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(string(body), "ready 1") {
		t.Fatalf("metrics: %s", body)
	}
	_ = lnAddr
}

func TestConcurrentInc(t *testing.T) {
	r := New()
	c := r.Counter("race_total", "")
	v := r.CounterVec("race_vec_total", "", "k")
	h := r.Histogram("race_seconds", "", []float64{1})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.Inc()
				v.Inc("a")
				h.Observe(0.2)
			}
		}()
	}
	wg.Wait()
	text := r.Gather()
	if !strings.Contains(text, "race_total 3200") {
		t.Fatal(text)
	}
	if !strings.Contains(text, `race_vec_total{k="a"} 3200`) {
		t.Fatal(text)
	}
	if !strings.Contains(text, "race_seconds_count 3200") {
		t.Fatal(text)
	}
}

func TestSanitizeLabel(t *testing.T) {
	if got := SanitizeLabel("exact", 16); got != "exact" {
		t.Fatal(got)
	}
	if got := SanitizeLabel("aether-memo", 16); got != "aether-memo" {
		t.Fatal(got)
	}
	if got := SanitizeLabel("bad value!", 16); got != "bad_value_" {
		t.Fatal(got)
	}
	if got := SanitizeLabel("", 8); got != "unknown" {
		t.Fatal(got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
