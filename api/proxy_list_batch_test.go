package api

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"ppeelink/models"
)

func TestProxyListMetricsRetainPerServerQuotaCycle(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/list.db"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.ProxyTraffic{}, &models.AgentRelayDay{}, &models.ProxyInbound{}, &models.Monitor{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	servers := []models.ProxyServer{{ID: 1, ResetDay: 1, TrafficLimit: 10}, {ID: 2, ResetDay: 15, TrafficLimit: 100}}
	traffic := []models.ProxyTraffic{
		{Day: "2026-11-21", ServerID: 1, UserID: 1, Up: 9},
		{Day: "2026-12-08", ServerID: 1, UserID: 1, Up: 10},
		{Day: "2026-11-21", ServerID: 2, UserID: 1, Up: 22},
		{Day: "2026-12-08", ServerID: 2, UserID: 2, Down: 4},
	}
	if err := db.Create(&traffic).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.AgentRelayDay{Day: "2026-12-08", ServerID: 2, Up: 5}).Error; err != nil {
		t.Fatal(err)
	}
	results, err := loadProxyServerMetrics(db, servers, now)
	if err != nil {
		t.Fatal(err)
	}
	one, two := results[1], results[2]
	if one.used != 10 || one.up != 10 || one.users != 1 || two.used != 31 || two.up != 5 || two.down != 4 || two.users != 1 {
		t.Fatalf("metrics changed: one=%+v two=%+v", one, two)
	}
}
