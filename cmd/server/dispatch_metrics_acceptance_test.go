package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Acceptance tests for the dispatch metrics spec
// (_bmad-output/implementation-artifacts/story-7-dispatch-metrics.md).
//
// They run the built server as a black box, with a fake MQTT broker and a fake
// REST service, so they do not depend on where the recording code lives.
// The numbered subtests match the numbered acceptance criteria.

const (
	fakeMQTTDelay = 20 * time.Millisecond
	fakeRESTDelay = 300 * time.Millisecond
)

func TestDispatchMetricsAcceptance(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "clock-server")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build server: %v\n%s", err, out)
	}

	tests := []struct {
		name          string
		senders       string
		device        string
		level         int
		mqttFails     bool
		restFails     bool
		wantStatus    int
		wantBody      string
		wantDurations map[string]float64
		wantErrors    map[string]float64
		wantPublishes int32
		wantRESTCalls int32
	}{
		{
			name: "1 REST only succeeds", senders: "rest", device: "clock-1", level: 50,
			wantStatus: http.StatusAccepted, wantBody: `{"result":"updated"}`,
			wantDurations: map[string]float64{"rest": 1},
			wantRESTCalls: 1,
		},
		{
			name: "2 REST only returns 500", senders: "rest", device: "clock-1", level: 50, restFails: true,
			wantStatus: http.StatusBadGateway, wantBody: `{"error":"command dispatch failed"}`,
			wantDurations: map[string]float64{"rest": 1},
			wantErrors:    map[string]float64{"rest": 1},
			wantRESTCalls: 1,
		},
		{
			name: "3 MQTT only succeeds", senders: "mqtt", device: "clock-1", level: 50,
			wantStatus: http.StatusAccepted, wantBody: `{"result":"updated"}`,
			wantDurations: map[string]float64{"mqtt": 1},
			wantPublishes: 1,
		},
		{
			name: "4 MQTT only every retry fails", senders: "mqtt", device: "clock-1", level: 50, mqttFails: true,
			wantStatus: http.StatusBadGateway, wantBody: `{"error":"command dispatch failed"}`,
			wantDurations: map[string]float64{"mqtt": 1},
			wantErrors:    map[string]float64{"mqtt": 1},
			wantPublishes: 3,
		},
		{
			name: "5 both enabled only REST fails", senders: "mqtt,rest", device: "clock-1", level: 50, restFails: true,
			wantStatus: http.StatusBadGateway, wantBody: `{"error":"command dispatch failed"}`,
			wantDurations: map[string]float64{"mqtt": 1, "rest": 1},
			wantErrors:    map[string]float64{"rest": 1},
			wantPublishes: 1, wantRESTCalls: 1,
		},
		{
			name: "6 invalid brightness", senders: "mqtt,rest", device: "clock-1", level: 101,
			wantStatus: http.StatusBadRequest, wantBody: `{"error":"invalid command"}`,
		},
		{
			name: "7 clock outside caller scope", senders: "mqtt,rest", device: "other-1", level: 50,
			wantStatus: http.StatusForbidden, wantBody: `{"error":"forbidden for target device"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			broker := startFakeBroker(t, tt.mqttFails)
			restURL, restCalls := startFakeREST(t, tt.restFails)
			baseURL := startServer(t, bin, tt.senders, broker.addr, restURL)

			status, body := sendBrightness(t, baseURL, tt.device, tt.level)
			if status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
			if body != tt.wantBody {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
			if got := broker.publishes.Load(); got != tt.wantPublishes {
				t.Errorf("broker received %d publishes, want %d", got, tt.wantPublishes)
			}
			if got := restCalls.Load(); got != tt.wantRESTCalls {
				t.Errorf("REST service received %d calls, want %d", got, tt.wantRESTCalls)
			}

			series := scrapeDispatchSeries(t, baseURL)
			assertPerAdapter(t, series, "clock_dispatch_duration_seconds_count", tt.wantDurations)
			assertPerAdapter(t, series, "clock_dispatch_errors_total", tt.wantErrors)

			// The histogram must hold each adapter's own send time, in seconds.
			sums := series["clock_dispatch_duration_seconds_sum"]
			if tt.wantDurations["rest"] > 0 {
				if got := sums["rest"]; got < fakeRESTDelay.Seconds() || got > 10 {
					t.Errorf("rest duration sum = %vs, want at least %vs", got, fakeRESTDelay.Seconds())
				}
			}
			if tt.wantDurations["mqtt"] > 0 {
				got := sums["mqtt"]
				if got < fakeMQTTDelay.Seconds() || got > 10 {
					t.Errorf("mqtt duration sum = %vs, want at least %vs", got, fakeMQTTDelay.Seconds())
				}
				if tt.wantDurations["rest"] > 0 && got >= fakeRESTDelay.Seconds() {
					t.Errorf("mqtt duration sum = %vs includes the REST send", got)
				}
			}
		})
	}
}

// assertPerAdapter checks the values of one metric. An absent series counts as zero.
func assertPerAdapter(t *testing.T, series map[string]map[string]float64, metric string, want map[string]float64) {
	t.Helper()
	for _, adapter := range []string{"mqtt", "rest"} {
		if got := series[metric][adapter]; got != want[adapter] {
			t.Errorf("%s{adapter=%q} = %v, want %v", metric, adapter, got, want[adapter])
		}
	}
}

var (
	seriesPattern = regexp.MustCompile(`^(clock_dispatch_\w+)\{([^}]*)\} (\S+)$`)
	labelPattern  = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// scrapeDispatchSeries returns metric name -> adapter -> value, and fails if a
// dispatch metric carries any label other than adapter (or the histogram's le).
func scrapeDispatchSeries(t *testing.T, baseURL string) map[string]map[string]float64 {
	t.Helper()
	resp, err := http.Get(baseURL + "/metrics")
	if err != nil {
		t.Fatalf("get /metrics: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", resp.StatusCode)
	}

	out := map[string]map[string]float64{}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "clock_dispatch_") {
			continue
		}
		m := seriesPattern.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("dispatch series without labels: %s", line)
			continue
		}
		adapter := ""
		for _, label := range labelPattern.FindAllStringSubmatch(m[2], -1) {
			switch {
			case label[1] == "adapter" && (label[2] == "mqtt" || label[2] == "rest"):
				adapter = label[2]
			case label[1] == "le" && strings.HasSuffix(m[1], "_bucket"):
			default:
				t.Errorf("unexpected label %s=%q in: %s", label[1], label[2], line)
			}
		}
		value, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			t.Fatalf("parse value in %q: %v", line, err)
		}
		if strings.HasSuffix(m[1], "_bucket") {
			continue
		}
		if out[m[1]] == nil {
			out[m[1]] = map[string]float64{}
		}
		out[m[1]][adapter] = value
	}
	return out
}

func sendBrightness(t *testing.T, baseURL, device string, level int) (int, string) {
	t.Helper()
	payload := fmt.Sprintf(`{"deviceId":%q,"level":%d}`, device, level)
	req, err := http.NewRequest(http.MethodPut, baseURL+"/commands/brightness", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("send command: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func startServer(t *testing.T, bin, senders, brokerAddr, restURL string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	var logs bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HTTP_ADDR=" + addr,
		"REQUIRE_TLS=false",
		"API_AUTH_CREDENTIALS=ops|test-token|clock-*",
		"ENABLED_SENDERS=" + senders,
		"MQTT_BROKER_URL=mqtt://" + brokerAddr,
		"ALLOW_INSECURE_MQTT=true",
		"CLOCK_REST_BASE_URL=" + restURL,
		"ALLOW_INSECURE_DOWNSTREAM_HTTP=true",
	}
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
		}
	})

	baseURL := "http://" + addr
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatal("server exited before it was healthy")
		default:
		}
		resp, err := http.Get(baseURL + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("server was not healthy within 15s")
	return ""
}

func startFakeREST(t *testing.T, fails bool) (string, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		time.Sleep(fakeRESTDelay)
		if fails {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, calls
}

// fakeBroker speaks just enough MQTT 3.1.1 for the server's QoS 1 publishes.
// When fails is set it accepts connections but drops them on every publish.
type fakeBroker struct {
	addr      string
	fails     bool
	publishes atomic.Int32
}

func startFakeBroker(t *testing.T, fails bool) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	b := &fakeBroker{addr: ln.Addr().String(), fails: fails}
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			go b.serve(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return b
}

func (b *fakeBroker) serve(conn net.Conn) {
	defer conn.Close()
	for {
		packetType, body, err := readMQTTPacket(conn)
		if err != nil {
			return
		}
		switch packetType {
		case 1: // CONNECT
			_, _ = conn.Write([]byte{0x20, 0x02, 0x00, 0x00})
		case 3: // PUBLISH
			b.publishes.Add(1)
			time.Sleep(fakeMQTTDelay)
			if b.fails || len(body) < 2 {
				return
			}
			topicEnd := 2 + int(binary.BigEndian.Uint16(body))
			if len(body) < topicEnd+2 {
				return
			}
			_, _ = conn.Write([]byte{0x40, 0x02, body[topicEnd], body[topicEnd+1]})
		}
	}
}

func readMQTTPacket(r io.Reader) (byte, []byte, error) {
	one := make([]byte, 1)
	if _, err := io.ReadFull(r, one); err != nil {
		return 0, nil, err
	}
	packetType := one[0] >> 4
	length, shift := 0, 0
	for {
		if _, err := io.ReadFull(r, one); err != nil {
			return 0, nil, err
		}
		length |= int(one[0]&0x7f) << shift
		if one[0]&0x80 == 0 {
			break
		}
		if shift += 7; shift > 21 {
			return 0, nil, fmt.Errorf("malformed remaining length")
		}
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	return packetType, body, err
}
