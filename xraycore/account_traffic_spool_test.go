package xraycore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type accountTestTransport func(*http.Request) (*http.Response, error)

func (rt accountTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return rt(req) }

func accountTestResponse(data string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data))}
}

func TestAccountTrafficLostAckAndAgentRestart(t *testing.T) {
	dir := t.TempDir()
	outbox, err := openAccountTrafficOutbox(dir)
	if err != nil || outbox.active() {
		t.Fatalf("new installation: %v", err)
	}
	if err := outbox.enable(); err != nil {
		t.Fatal(err)
	}
	outbox.collect(map[string]Counter{"u7": {Up: 100}})
	if _, err := outbox.prepare(true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, accountTrafficSpoolFile))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("account spool permissions: %v %v", info, err)
	}

	var applied = map[string]bool{}
	var total int64
	var seen []AccountTrafficBatch
	replyLost := true
	batchSupport := true
	run := func(out *Report) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		src := &HTTPSource{Panel: "http://panel.example", Token: "test-secret", Client: &http.Client{Transport: accountTestTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/v1/agent/spec":
				if batchSupport {
					return accountTestResponse(`{"code":"00000","data":{"trafficBatchVersion":1}}`), nil
				}
				return accountTestResponse(`{"code":"00000","data":{}}`), nil
			case "/api/v1/agent/report":
				var received Report
				if err := json.NewDecoder(req.Body).Decode(&received); err != nil {
					t.Fatal(err)
				}
				*out = received
				cancel()
				if out.TrafficBatch == nil {
					return accountTestResponse(`{"code":"00000"}`), nil
				}
				if len(out.Traffic) != 0 {
					t.Fatalf("batch also carried legacy counters: %+v", out)
				}
				b := *out.TrafficBatch
				seen = append(seen, b)
				if !applied[b.ID()] {
					applied[b.ID()] = true
					total += b.Counters["u7"].Up + b.Counters["u7"].Down
				}
				if replyLost {
					replyLost = false
					return nil, errors.New("simulated lost reply")
				}
				return accountTestResponse(`{"code":"00000","data":{"trafficBatchId":"` + b.ID() + `"}}`), nil
			default:
				t.Fatalf("unexpected route: %s", req.URL.Path)
				return nil, errors.New("unexpected route")
			}
		})}}
		if RunLoop(ctx, src, NewRunner(dir, "test-xray"), time.Hour) {
			t.Fatal("RunLoop unexpectedly uninstalled the service")
		}
	}

	var report Report
	run(&report)
	outbox, err = openAccountTrafficOutbox(dir)
	if err != nil || outbox.state.Current == nil {
		t.Fatalf("lost ACK discarded the spool: %v", err)
	}
	outbox.collect(map[string]Counter{"u7": {Down: 30}})
	if _, err := outbox.prepare(false); err != nil {
		t.Fatal(err)
	}

	batchSupport = false
	report = Report{}
	run(&report)
	if len(seen) != 1 || report.TrafficBatch != nil || len(report.Traffic) != 0 || !strings.Contains(report.Error, "账户流量积压") {
		t.Fatalf("panel rollback sent or hid queued payload: %+v", report)
	}
	batchSupport = true
	run(&report)
	run(&report)
	if total != 130 || len(seen) != 3 || seen[0].ID() != seen[1].ID() || seen[0].Counters["u7"] != seen[1].Counters["u7"] ||
		seen[2].Sequence != seen[1].Sequence+1 || seen[2].Counters["u7"].Down != 30 {
		t.Fatalf("restart did not preserve batches: total=%d seen=%+v", total, seen)
	}
	outbox, err = openAccountTrafficOutbox(dir)
	if err != nil || outbox.hasPending() {
		t.Fatalf("acknowledged batches still pending: %v", err)
	}
}

func TestAccountTrafficHTTPRequiresExplicitAcknowledgement(t *testing.T) {
	b := AccountTrafficBatch{StreamID: "0123456789abcdef0123456789abcdef", Sequence: 1, Counters: map[string]Counter{"u7": {Up: 5}}}
	tests := []struct {
		name string
		data string
		err  bool
	}{
		{"legacy panel", `{"code":"00000"}`, true},
		{"empty ACK", `{"code":"00000","data":{}}`, true},
		{"wrong ACK", `{"code":"00000","data":{"trafficBatchId":"other"}}`, true},
		{"right ACK", `{"code":"00000","data":{"trafficBatchId":"` + b.ID() + `"}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := &HTTPSource{Panel: "http://panel.example", Client: &http.Client{Transport: accountTestTransport(func(req *http.Request) (*http.Response, error) {
				return accountTestResponse(tc.data), nil
			})}}
			if err := src.Report(context.Background(), Report{TrafficBatch: &b}); (err != nil) != tc.err {
				t.Fatalf("ack err=%v, want error=%v", err, tc.err)
			}
		})
	}
	src := &HTTPSource{Panel: "http://panel.example", Client: &http.Client{Transport: accountTestTransport(func(req *http.Request) (*http.Response, error) {
		var report Report
		if err := json.NewDecoder(req.Body).Decode(&report); err != nil || report.Traffic["u7"].Up != 5 || report.TrafficBatch != nil {
			t.Fatalf("invalid legacy report %+v: %v", report, err)
		}
		return accountTestResponse(`{"code":"00000"}`), nil
	})}}
	if err := src.Report(context.Background(), Report{Traffic: b.Counters}); err != nil {
		t.Fatal(err)
	}
}

func TestAccountTrafficCapabilityDoesNotChangeRuntimeRevision(t *testing.T) {
	spec := Spec{Enabled: true, APIPort: 10085}
	before := spec.Rev()
	spec.TrafficBatchVersion = AccountTrafficBatchVersion
	if spec.Rev() != before {
		t.Fatal("account reporting capability forced an Xray config change")
	}
}

func TestAccountTrafficNewAgentWithOldPanelSendsLegacyCounters(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var statsCalls atomic.Int32
	stats := statsTestServer(t, &statsCalls, false)
	defer stats.Stop()
	go stats.Serve(listener)
	runner := statsTestRunner(t, listener.Addr().(*net.TCPAddr).Port)
	runner.Dir = t.TempDir()
	spec := Spec{Enabled: true, Inbounds: []InboundSpec{{Port: 24443}}}
	runner.rev = spec.Rev() // existing healthy Xray; no process installation
	specBody, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var received Report
	src := &HTTPSource{Panel: "http://legacy-panel.example", Client: &http.Client{Transport: accountTestTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/agent/spec":
			return accountTestResponse(`{"code":"00000","data":` + string(specBody) + "}}"), nil
		case "/api/v1/agent/report":
			if err := json.NewDecoder(req.Body).Decode(&received); err != nil {
				t.Fatal(err)
			}
			cancel()
			return accountTestResponse(`{"code":"00000"}`), nil
		default:
			return nil, errors.New("unexpected path " + req.URL.Path)
		}
	})}}
	RunLoop(ctx, src, runner, time.Hour)
	if statsCalls.Load() != 1 || received.Traffic["u7"].Up != 123 || received.TrafficBatch != nil {
		t.Fatalf("legacy usage: calls=%d report=%+v", statsCalls.Load(), received)
	}
	if _, err := os.Stat(filepath.Join(runner.Dir, accountTrafficSpoolFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old panel must not activate batched accounting: %v", err)
	}
}
