package api

import (
	"testing"
	"time"

	"ppeelink/models"
)

func TestApplyProbeResultsPolicies(t *testing.T) {
	setupTestDB(t)
	if err := models.DB.AutoMigrate(&models.ProxyServer{}, &models.Probe{}, &models.ProbeResult{}); err != nil {
		t.Fatal(err)
	}
	probe := models.Probe{Name: "JP", Enabled: true}
	if err := models.DB.Create(&probe).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Create(&models.ProbeResult{
		ProbeID: probe.ID, NodeID: 1, Kind: "tcp", Success: true, RTT: 42, CheckedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	items := []NodeOverviewItem{
		{ID: 1, Valid: false, rtt: -1},
		{ID: 2, Valid: true, rtt: 10},
	}
	applyProbeResults(items)

	if !items[0].Valid || items[0].UserValid == nil || !*items[0].UserValid {
		t.Fatalf("probe success should mark node valid: %+v", items[0])
	}
	if items[0].rtt != 42 || items[0].UserRTT == nil || *items[0].UserRTT != 42 {
		t.Fatalf("probe rtt should replace failed panel rtt, got %d", items[0].rtt)
	}
	if len(items[0].Probes) != 1 || !items[0].Probes[0].Success {
		t.Fatalf("probe status not attached: %+v", items[0].Probes)
	}
	if !items[1].Valid || items[1].rtt != 10 || items[1].UserValid != nil {
		t.Fatalf("node without probe results should remain unchanged: %+v", items[1])
	}
}
