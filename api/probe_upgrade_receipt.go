package api

import (
	"strings"
	"sync"
	"time"
)

const probeUpgradeReceiptWindow = 2 * time.Minute

// The panel retains one recent receipt per device, not an upgrade history.
// The Agent protocol has no process identity, so a same-version restart
// cannot be confirmed by subsequent polls alone.
type probeUpgradeReceipt struct {
	Status        string     `json:"status"`
	TargetVersion string     `json:"targetVersion"`
	RequestedAt   time.Time  `json:"requestedAt"`
	DeliveredAt   *time.Time `json:"deliveredAt,omitempty"`
	ReportedAt    *time.Time `json:"reportedAt,omitempty"`
	Error         string     `json:"error,omitempty"`

	jobID          string
	initialVersion string
}

type probeUpgradeTracker struct {
	mu       sync.Mutex
	receipts map[uint]probeUpgradeReceipt
}

var probeUpgrades = &probeUpgradeTracker{receipts: make(map[uint]probeUpgradeReceipt)}

func (r *probeUpgradeReceipt) expire(now time.Time) {
	if !now.Before(r.RequestedAt.Add(probeUpgradeReceiptWindow)) &&
		(r.Status == "queued" || r.Status == "waiting-version") {
		r.Status = "unconfirmed"
	}
}

func normalizeProbeVersion(version string) string {
	return strings.TrimPrefix(strings.TrimSpace(version), "v")
}

func (u *probeUpgradeTracker) begin(id uint, jobID, initialVersion string, now time.Time) (probeUpgradeReceipt, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	old := u.receipts[id]
	old.expire(now)
	if old.Status == "queued" || old.Status == "waiting-version" {
		return old, false
	}
	r := probeUpgradeReceipt{
		Status: "queued", TargetVersion: latestUserAgentVersion, RequestedAt: now,
		jobID: jobID, initialVersion: normalizeProbeVersion(initialVersion),
	}
	u.receipts[id] = r
	return r, true
}

func (u *probeUpgradeTracker) get(id uint, now time.Time) *probeUpgradeReceipt {
	u.mu.Lock()
	defer u.mu.Unlock()
	r, ok := u.receipts[id]
	if !ok {
		return nil
	}
	r.expire(now)
	return &r
}

func (u *probeUpgradeTracker) forget(id uint) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.receipts, id)
}

func (u *probeUpgradeTracker) discard(id uint, jobID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.receipts[id].jobID == jobID {
		delete(u.receipts, id)
	}
}

func (u *probeUpgradeTracker) deliver(id uint, jobID string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.receipts[id]
	r.expire(now)
	if r.jobID != jobID || r.Status != "queued" {
		return false
	}
	r.Status, r.DeliveredAt = "waiting-version", &now
	u.receipts[id] = r
	return true
}

func (u *probeUpgradeTracker) observeVersion(id uint, version string, receivedAt time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.receipts[id]
	r.expire(receivedAt)
	if r.Status != "waiting-version" || r.DeliveredAt == nil ||
		!receivedAt.After(*r.DeliveredAt) || normalizeProbeVersion(version) != r.TargetVersion {
		return
	}
	r.Status, r.ReportedAt = "verified", &receivedAt
	if r.initialVersion == r.TargetVersion {
		r.Status = "restart-unverified"
	}
	u.receipts[id] = r
}

func (u *probeUpgradeTracker) acknowledge(id uint, jobID string, outcome jobOutcome, now time.Time) {
	if outcome.OK {
		return // The existing protocol acknowledges before the process restarts.
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.receipts[id]
	r.expire(now)
	if r.jobID != jobID || r.Status != "waiting-version" {
		return
	}
	r.Status, r.Error = "failed", outcome.Error
	u.receipts[id] = r
}
