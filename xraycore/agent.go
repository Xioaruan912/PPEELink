package xraycore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/Xioaruan912/PPEELink/monitorcore"
	"github.com/Xioaruan912/PPEELink/relaycore"
)

// Source 期望状态的来源与回报去向：面板本机直接读写数据库，远程 agent 走 HTTPS。
// AgentVersion 由 agent 主程序注入，随每次回报发送给面板。
var AgentVersion = "dev"

type Source interface {
	Spec(ctx context.Context) (Spec, error)
	Report(ctx context.Context, report Report) error
}

// SpecWaiter 是可选的长轮询秒级唤醒接口，由 HTTPSource 实现；支持旧面板优雅回退至周期轮询。
type SpecWaiter interface {
	WaitSpecChange(ctx context.Context, since uint64) (changed bool, nextSeq uint64, err error)
}

// Updater 是可自更新的远端来源。HTTPSource 实现；面板本机来源不需要。
type Updater interface {
	Update(ctx context.Context, hash string) error
}

// RunLoop 周期性地拉取期望状态、应用到 xray，并回报流量与运行状态。
// 新面板使用落盘的账户流量批次，旧面板继续使用内存增量。
// 面板要求卸载时，卸载 xray 并回报成功后返回 true。
func RunLoop(ctx context.Context, src Source, runner *Runner, interval time.Duration) bool {
	if interval <= 0 {
		interval = time.Minute
	}
	relays := relaycore.NewManager(runner.Dir)
	defer relays.Close()
	relayRestoreErr := relays.Restore(ctx)
	pending := map[string]Counter{}
	outbox, outboxLoadErr := openAccountTrafficOutbox(runner.Dir)
	collectAccountTraffic := func(traffic map[string]Counter) {
		if outbox.active() {
			outbox.collect(traffic)
		} else if outboxLoadErr == nil {
			for email, c := range traffic {
				p := pending[email]
				pending[email] = Counter{Up: p.Up + c.Up, Down: p.Down + c.Down}
			}
		}
	}
	flushAccountTraffic := func(report Report, supported bool) error {
		if outboxLoadErr != nil {
			return outboxLoadErr
		}
		for outbox.active() && outbox.hasPending() {
			batch, err := outbox.prepare(supported)
			if err != nil {
				return err
			}
			if batch == nil {
				return fmt.Errorf("面板不支持待确认的账户流量批次")
			}
			report.TrafficBatch = batch
			if err := src.Report(ctx, report); err != nil {
				return err
			}
			if err := outbox.acknowledge(); err != nil {
				return err
			}
		}
		return nil
	}
	websiteBatchID, pendingWebsites, spoolLoadErr := loadWebsiteBatch(runner.Dir)
	ackWebsites := func() {
		if len(pendingWebsites) > 0 {
			if err := clearWebsiteBatch(runner.Dir); err != nil {
				// Replaying an acknowledged on-disk batch is safe: the panel
				// retains its receipt. Never change its ID on restore.
				log.Printf("[agent] 清理已确认网站批次失败: %v", err)
			}
		}
		pendingWebsites, websiteBatchID = nil, ""
	}
	collectWebsites := func() error {
		if spoolLoadErr != nil {
			return fmt.Errorf("恢复网站流量批次失败: %w", spoolLoadErr)
		}
		// Never add newly drained counters to a batch which may already have
		// committed remotely. Retries must retain both ID and exact payload.
		if len(pendingWebsites) == 0 {
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				return fmt.Errorf("创建网站流量批次失败: %w", err)
			}
			pendingWebsites = runner.CollectWebsiteTraffic()
			if len(pendingWebsites) > 0 {
				websiteBatchID = hex.EncodeToString(id[:])
			}
		}
		if len(pendingWebsites) > 0 {
			return saveWebsiteBatch(runner.Dir, websiteBatchID, pendingWebsites)
		}
		return nil
	}
	collector := monitorcore.NewCollector()
	var lastMonitor time.Time
	tick := func() bool {
		if ctx.Err() != nil {
			return false
		}
		report := Report{ProxyFeatures: 7, Arch: runtime.GOARCH, AgentVersion: AgentVersion, AgentHash: ExecutableHash(), Traffic: map[string]Counter{}, Online: map[string]int{}}
		spec, err := src.Spec(ctx)
		if relayRestoreErr != nil {
			report.Error = "恢复端口转发失败: " + relayRestoreErr.Error()
			relayRestoreErr = nil
		}
		batchSupported := err == nil && spec.TrafficBatchVersion == AccountTrafficBatchVersion
		if batchSupported && len(pending) == 0 && outboxLoadErr == nil && !outbox.active() {
			if enableErr := outbox.enable(); enableErr != nil {
				report.Error = "初始化账户流量批次失败: " + enableErr.Error()
			}
		}
		if err == nil && spec.Uninstall {
			if relayErr := relays.Apply(ctx, nil); relayErr != nil {
				report.Error = "停止端口转发失败: " + relayErr.Error()
				report.Relays = relays.Status()
				_ = src.Report(ctx, report)
				return false
			}
			report.Relays = relays.Status()
			// 先收最后一轮流量，再卸载
			if outboxLoadErr == nil {
				traffic, _, _ := runner.Collect(ctx)
				collectAccountTraffic(traffic)
				if outbox.active() {
					if _, prepareErr := outbox.prepare(false); prepareErr != nil {
						report.Error = "卸载前保存账户流量失败: " + prepareErr.Error()
						_ = src.Report(ctx, report)
						return false
					}
				}
			}
			// Stop forwarding before draining final counters. Do not delete the
			// spool directory until every batch has a confirmed panel receipt.
			if err := runner.Apply(ctx, Spec{Enabled: false}); err != nil {
				report.Error = "卸载前停止代理失败: " + err.Error()
				_ = src.Report(ctx, report)
				return false
			}
			for {
				if err := collectWebsites(); err != nil {
					report.Error = err.Error()
					_ = src.Report(ctx, report)
					return false
				}
				if len(pendingWebsites) == 0 {
					break
				}
				report.WebsiteTraffic, report.WebsiteBatchID = pendingWebsites, websiteBatchID
				if err := src.Report(ctx, report); err != nil {
					return false
				}
				ackWebsites()
			}
			report.WebsiteTraffic, report.WebsiteBatchID = nil, ""
			if err := flushAccountTraffic(report, batchSupported); err != nil {
				report.Error = "卸载前账户流量补报失败: " + err.Error()
				_ = src.Report(ctx, report)
				return false
			}
			if err := runner.Uninstall(); err != nil {
				log.Printf("[xray] 卸载失败: %v", err)
				report.Error = "卸载失败: " + err.Error()
			} else {
				report.Uninstalled = true
			}
			report.Traffic = pending
			if err := src.Report(ctx, report); err != nil {
				log.Printf("[xray] 回报卸载结果失败: %v", err)
				return false
			}
			pending = map[string]Counter{}
			return report.Uninstalled
		}
		if err != nil {
			report.Error = "获取配置失败: " + err.Error()
		} else {
			relaySpecs := spec.Relays
			if !spec.Enabled {
				relaySpecs = nil
			}
			if relayErr := relays.Apply(ctx, relaySpecs); relayErr != nil {
				if report.Error != "" {
					report.Error += "; "
				}
				report.Error += "应用端口转发失败: " + relayErr.Error()
			}

			if spec.AgentUpdate && spec.AgentHash != "" && report.AgentHash != spec.AgentHash {
				if updater, ok := src.(Updater); ok {
					// Persist/flush queued website data before replacing this process.
					flushErr := flushAccountTraffic(report, batchSupported)
					if flushErr == nil {
						flushErr = collectWebsites()
					}
					if flushErr == nil {
						report.WebsiteTraffic, report.WebsiteBatchID = pendingWebsites, websiteBatchID
						report.Rev = runner.Rev()
						report.Relays = relays.Status()
						report.Running, _ = runner.Status()
						flushErr = src.Report(ctx, report)
						if flushErr == nil {
							ackWebsites()
						}
						report.WebsiteTraffic, report.WebsiteBatchID = nil, ""
					}
					if flushErr != nil {
						report.Error = "agent 更新前流量补报失败: " + flushErr.Error()
					} else if updateErr := updater.Update(ctx, spec.AgentHash); updateErr != nil {
						report.Error = "agent 自更新失败: " + updateErr.Error()
					}
				}
			}
			if applyErr := runner.Apply(ctx, spec); applyErr != nil {
				if report.Error != "" {
					report.Error = errors.Join(errors.New(report.Error), applyErr).Error()
				} else {
					report.Error = applyErr.Error()
				}
			}
		}
		if spec.Monitor != nil && spec.Monitor.Enabled {
			interval := time.Duration(spec.Monitor.IntervalSeconds) * time.Second
			if interval <= 0 {
				interval = time.Minute
			}
			if lastMonitor.IsZero() || time.Since(lastMonitor) >= interval {
				metric := collector.Collect()
				report.Monitor = &metric
				lastMonitor = time.Now()
			}
		}
		var online map[string]int
		accountErr := outboxLoadErr
		if accountErr == nil {
			var traffic map[string]Counter
			traffic, online, err = runner.Collect(ctx)
			if err != nil && report.Error == "" {
				report.Error = err.Error()
			}
			collectAccountTraffic(traffic)
			if outbox.active() {
				report.TrafficBatch, accountErr = outbox.prepare(batchSupported)
				if accountErr == nil && !batchSupported && outbox.hasPending() {
					accountErr = fmt.Errorf("等待支持账户流量批次的面板")
				}
			}
		}
		if accountErr != nil {
			if report.Error != "" {
				report.Error += "; "
			}
			report.Error += "账户流量积压: " + accountErr.Error()
		}
		if err := collectWebsites(); err != nil {
			if report.Error != "" {
				report.Error += "; "
			}
			report.Error += "网站流量持久化失败: " + err.Error()
		}
		report.WebsiteTraffic, report.WebsiteBatchID = pendingWebsites, websiteBatchID
		report.Traffic = pending
		report.Online = online
		report.Rev = runner.Rev()
		var runtimeError string
		report.Running, runtimeError = runner.Status()
		if report.Error == "" {
			report.Error = runtimeError
		}
		report.Relays = relays.Status()
		report.XrayVersion = runner.Version()
		tuning := ReadNetworkTuning()
		report.BBR = tuning.BBR
		report.Qdisc = tuning.Qdisc
		report.RmemMax = tuning.RmemMax
		report.WmemMax = tuning.WmemMax
		report.Certificates = runner.CertificateReports()
		if err := src.Report(ctx, report); err != nil {
			log.Printf("[xray] 回报失败（流量将在下一轮补报）: %v", err)
			return false
		}
		pending = map[string]Counter{}
		if report.TrafficBatch != nil {
			if err := outbox.acknowledge(); err != nil {
				log.Printf("[agent] 保存账户流量确认失败: %v", err)
			}
		}
		ackWebsites()
		return false
	}
	if tick() {
		return true
	}
	wakeCh := make(chan struct{}, 1)
	if waiter, ok := src.(SpecWaiter); ok {
		go func() {
			var seq uint64
			backoff := 2 * time.Second
			for {
				if ctx.Err() != nil {
					return
				}
				changed, nextSeq, err := waiter.WaitSpecChange(ctx, seq)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(backoff):
					}
					if backoff < 30*time.Second {
						backoff *= 2
						if backoff > 30*time.Second {
							backoff = 30 * time.Second
						}
					}
					continue
				}
				backoff = 2 * time.Second
				if nextSeq > seq {
					seq = nextSeq
				}
				if changed {
					select {
					case wakeCh <- struct{}{}:
					default:
					}
					// 防滥用冷却：连续变更至少间隔 2 秒再重连等待
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
					}
				}
			}
		}()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var lastTick time.Time
	for {
		select {
		case <-ctx.Done():
			return false
		case <-wakeCh:
			if !lastTick.IsZero() && time.Since(lastTick) < 2*time.Second {
				continue
			}
			lastTick = time.Now()
			if tick() {
				return true
			}
		case <-ticker.C:
			lastTick = time.Now()
			if tick() {
				return true
			}
		}
	}
}

// HTTPSource 远程 agent 使用：凭令牌向面板拉取配置、回报状态。
type HTTPSource struct {
	Panel  string // 面板地址，如 https://panel.example.com
	Token  string
	Client *http.Client
}

func (h *HTTPSource) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.Panel, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Agent "+h.Token)
	req.Header.Set("Content-Type", "application/json")
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var envelope struct {
		Code string          `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || resp.StatusCode != http.StatusOK || envelope.Code != "00000" {
		if envelope.Msg != "" {
			return fmt.Errorf("面板返回 HTTP %d: %s", resp.StatusCode, envelope.Msg)
		}
		return fmt.Errorf("面板返回 HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(envelope.Data, out)
	}
	return nil
}

func (h *HTTPSource) Spec(ctx context.Context) (Spec, error) {
	var spec Spec
	err := h.do(ctx, http.MethodGet, "/api/v1/agent/spec?arch="+runtime.GOARCH, nil, &spec)
	return spec, err
}

func (h *HTTPSource) Report(ctx context.Context, report Report) error {
	if report.TrafficBatch == nil {
		return h.do(ctx, http.MethodPost, "/api/v1/agent/report", report, nil)
	}
	var ack struct {
		TrafficBatchID string `json:"trafficBatchId"`
	}
	if err := h.do(ctx, http.MethodPost, "/api/v1/agent/report", report, &ack); err != nil {
		return err
	}
	if ack.TrafficBatchID != report.TrafficBatch.ID() {
		return fmt.Errorf("面板未确认账户流量批次")
	}
	return nil
}

func (h *HTTPSource) WaitSpecChange(ctx context.Context, since uint64) (bool, uint64, error) {
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	path := fmt.Sprintf("/api/v1/agent/spec/wait?since=%d&timeout=40", since)
	req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, strings.TrimRight(h.Panel, "/")+path, nil)
	if err != nil {
		return false, since, err
	}
	req.Header.Set("Authorization", "Agent "+h.Token)
	client := &http.Client{Timeout: 55 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false, since, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return false, since, fmt.Errorf("spec wait HTTP %d", resp.StatusCode)
	}
	var env struct {
		Code string `json:"code"`
		Data struct {
			Changed bool   `json:"changed"`
			Seq     uint64 `json:"seq"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != "00000" {
		return false, since, fmt.Errorf("spec wait invalid payload")
	}
	return env.Data.Changed, env.Data.Seq, nil
}
