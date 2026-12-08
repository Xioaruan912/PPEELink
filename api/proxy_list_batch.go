package api

import (
	"time"

	"gorm.io/gorm"
	"ppeelink/models"
)

type proxyServerMetrics struct {
	up, down, used int64
	users          int
	inbounds       []models.ProxyInbound
	agentHash      string
}

// One query per relation, not per server. Daily totals are reusable across
// billing windows even when each server has a different monthly reset day.
func loadProxyServerMetrics(db *gorm.DB, servers []models.ProxyServer, now time.Time) (map[uint]*proxyServerMetrics, error) {
	stats := make(map[uint]*proxyServerMetrics, len(servers))
	if len(servers) == 0 {
		return stats, nil
	}
	day := now.Format(time.DateOnly)
	earliest := day
	starts := make(map[uint]string, len(servers))
	for _, server := range servers {
		start, _ := quotaPeriod(now, server.ResetDay)
		bound := start.Format(time.DateOnly)
		if bound < earliest {
			earliest = bound
		}
		stats[server.ID] = &proxyServerMetrics{inbounds: []models.ProxyInbound{}}
		starts[server.ID] = bound
	}
	var inbounds []models.ProxyInbound
	if err := db.Order("id asc").Find(&inbounds).Error; err != nil {
		return nil, err
	}
	for _, inbound := range inbounds {
		if stat := stats[inbound.ServerID]; stat != nil {
			stat.inbounds = append(stat.inbounds, inbound)
		}
	}
	var monitors []models.Monitor
	if err := db.Select("proxy_server_id", "agent_hash").Where("proxy_server_id IS NOT NULL").Find(&monitors).Error; err != nil {
		return nil, err
	}
	for _, monitor := range monitors {
		if monitor.ProxyServerID != nil {
			if stat := stats[*monitor.ProxyServerID]; stat != nil {
				stat.agentHash = monitor.AgentHash
			}
		}
	}

	type dailyServerTraffic struct {
		ServerID uint
		Day      string
		Up, Down int64
		Users    int
	}
	var daily []dailyServerTraffic
	if err := db.Model(&models.ProxyTraffic{}).
		Select("server_id, day, SUM(up) AS up, SUM(down) AS down, COUNT(DISTINCT user_id) AS users").
		Where("day >= ?", earliest).Group("server_id, day").Scan(&daily).Error; err != nil {
		return nil, err
	}
	if db.Migrator().HasTable(&models.AgentRelayDay{}) {
		var relays []dailyServerTraffic
		if err := db.Model(&models.AgentRelayDay{}).
			Select("server_id, day, SUM(up) AS up, SUM(down) AS down").
			Where("day >= ?", earliest).Group("server_id, day").Scan(&relays).Error; err != nil {
			return nil, err
		}
		daily = append(daily, relays...)
	}
	for _, row := range daily {
		stat := stats[row.ServerID]
		if stat == nil {
			continue
		}
		if row.Day >= starts[row.ServerID] {
			stat.used += row.Up + row.Down
		}
		if row.Day == day {
			stat.up += row.Up
			stat.down += row.Down
			stat.users += row.Users
		}
	}
	return stats, nil
}

func loadProxyAccounts(db *gorm.DB, now time.Time) ([]accountView, error) {
	var users []models.User
	if err := db.Order("id asc").Find(&users).Error; err != nil {
		return nil, err
	}
	var rows []models.ProxyAccount
	if err := db.Find(&rows).Error; err != nil {
		return nil, err
	}
	accounts := make(map[int]models.ProxyAccount, len(rows))
	for _, row := range rows {
		accounts[row.UserID] = row
	}
	var daily []struct {
		UserID int
		Total  int64
	}
	if err := db.Model(&models.ProxyTraffic{}).Where("day = ?", now.Format(time.DateOnly)).
		Select("user_id, SUM(up+down) AS total").Group("user_id").Scan(&daily).Error; err != nil {
		return nil, err
	}
	today := make(map[int]int64, len(daily))
	for _, row := range daily {
		today[row.UserID] = row.Total
	}
	list := make([]accountView, 0, len(users))
	for _, u := range users {
		acc, ok := accounts[u.ID]
		if !ok {
			acc = models.ProxyAccount{UserID: u.ID}
		}
		list = append(list, accountView{ProxyAccount: acc, Username: u.Username, Nickname: u.Nickname,
			TodayBytes: today[u.ID], Active: !u.Disabled && acc.Active(now)})
	}
	return list, nil
}
