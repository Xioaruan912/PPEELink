package api

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"ppeelink/models"

	"github.com/gin-gonic/gin"
)

// 暂不下发：下面几种情况下节点不会出现在订阅里，条件解除后自动恢复。
//   - 手动关闭订阅下发滑块；
//   - 手动暂停到某个日期（例如节点本月流量用完）；
//   - 自建服务器本月流量超出上限，到重置日恢复。

const (
	blockPaused   = "paused"
	blockServer   = "server-quota"
	blockDisabled = "delivery-disabled"
)

// deliveryBlock 节点暂不下发的原因。Until 为预计恢复时间，未知时为空。
type deliveryBlock struct {
	Kind   string     `json:"kind"`
	Reason string     `json:"reason"`
	Until  *time.Time `json:"until,omitempty"`
}

// undeliverableNodes 计算此刻所有暂不下发的节点。同一节点有多个原因时取最先命中的。
func undeliverableNodes(now time.Time) map[int]deliveryBlock {
	blocks, _ := undeliverableNodesTx(models.DB, now)
	return blocks
}
func undeliverableNodesTx(tx *gorm.DB, now time.Time) (map[int]deliveryBlock, error) {
	blocks := map[int]deliveryBlock{}
	add := func(id int, b deliveryBlock) {
		if _, ok := blocks[id]; !ok {
			blocks[id] = b
		}
	}

	var disabled []int
	if err := tx.Model(&models.Node{}).Where("delivery_disabled = ?", true).Pluck("id", &disabled).Error; err != nil {
		return blocks, err
	}
	for _, id := range disabled {
		add(id, deliveryBlock{Kind: blockDisabled, Reason: "已关闭订阅下发"})
	}
	var paused []models.Node
	if err := tx.Select("id", "paused_until", "pause_note").Where("paused_until > ?", now).Find(&paused).Error; err != nil {
		return blocks, err
	}
	for _, n := range paused {
		reason := "手动暂停"
		if n.PauseNote != "" {
			reason += "：" + n.PauseNote
		}
		add(n.ID, deliveryBlock{Kind: blockPaused, Reason: reason, Until: n.PausedUntil})
	}

	var servers []models.ProxyServer
	if err := tx.Where("traffic_limit > 0").Find(&servers).Error; err != nil {
		return blocks, err
	}
	for _, s := range servers {
		q, err := serverQuotaTx(tx, s, now)
		if err != nil {
			return blocks, err
		}
		if !q.Over {
			continue
		}
		until := q.ResetAt
		ids, err := serverNodeIDsTx(tx, s)
		if err != nil {
			return blocks, err
		}
		for _, id := range ids {
			add(id, deliveryBlock{Kind: blockServer, Reason: "自建服务器本月流量已用完", Until: &until})
		}
	}

	return blocks, nil
}

// NodeDelivery controls subscription inclusion without hiding/stopping a node.
func NodeDelivery(c *gin.Context) {
	var req struct {
		ID      int   `json:"id"`
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&req) != nil || req.ID <= 0 || req.Enabled == nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "请提供节点 id 和下发状态"})
		return
	}
	err := models.DB.Transaction(func(tx *gorm.DB) error {
		var n models.Node
		if err := tx.First(&n, req.ID).Error; err != nil {
			return err
		}
		return tx.Model(&n).Update("delivery_disabled", !*req.Enabled).Error
	})
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(404, gin.H{"code": "40400", "msg": "节点不存在"})
		} else {
			c.JSON(500, gin.H{"code": "50000", "msg": "保存下发状态失败"})
		}
		return
	}
	InvalidateOverview()
	c.JSON(200, gin.H{"code": "00000", "data": gin.H{"enabled": *req.Enabled}, "msg": map[bool]string{true: "已开启订阅下发", false: "已关闭订阅下发，节点仍保留在列表中"}[*req.Enabled]})
}

type nodeForceDeliverRequest struct {
	ID           int  `json:"id"`
	ForceDeliver bool `json:"forceDeliver"`
}

// NodeForceDeliver 设置节点是否忽略“检测无效”照常下发。
// 只覆盖健康检测，手动暂停与服务器额度限制仍然生效。
// POST /api/v1/nodes/deliver
func NodeForceDeliver(c *gin.Context) {
	var req nodeForceDeliverRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "节点 id 无效"})
		return
	}
	var n models.Node
	if err := models.DB.First(&n, req.ID).Error; err != nil {
		c.JSON(404, gin.H{"code": "40400", "msg": "节点不存在"})
		return
	}
	if err := models.DB.Model(&n).Update("force_deliver", req.ForceDeliver).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "保存失败"})
		return
	}
	InvalidateOverview()
	msg := "已恢复按检测结果下发"
	if req.ForceDeliver {
		msg = "已设为始终下发，检测无效也不会被排除"
	}
	c.JSON(200, gin.H{"code": "00000", "msg": msg})
}

// serverNodeIDs 找出某台自建服务器当前生成的节点。单一「自建」分组里不能再用
// 分组名区分服务器，因此用服务器入站对应的节点名 + 自动节点标记精确匹配。
func serverNodeIDs(server models.ProxyServer) []int {
	ids, _ := serverNodeIDsTx(models.DB, server)
	return ids
}
func serverNodeIDsTx(tx *gorm.DB, server models.ProxyServer) ([]int, error) {
	var inbounds []models.ProxyInbound
	if err := tx.Where("server_id = ?", server.ID).Find(&inbounds).Error; err != nil {
		return nil, err
	}
	names := make([]string, 0, len(inbounds))
	for _, in := range inbounds {
		names = append(names, inboundName(server, in))
	}
	if len(names) == 0 {
		return nil, nil
	}
	var ids []int
	if err := tx.Model(&models.Node{}).
		Where("name IN ? AND source = ?", names, selfHostedSource).
		Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// excludedNode 订阅预览里展示的暂不下发节点。
type excludedNode struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	deliveryBlock
}

// filterDeliverable 去掉手动关闭下发、手动暂停或服务器流量超限的节点。
func filterDeliverable(nodes []models.Node, blocks map[int]deliveryBlock) ([]models.Node, []excludedNode) {
	kept := make([]models.Node, 0, len(nodes))
	excluded := []excludedNode{}
	for _, n := range nodes {
		if b, ok := blocks[n.ID]; ok {
			excluded = append(excluded, excludedNode{ID: n.ID, Name: n.Name, deliveryBlock: b})
			continue
		}
		kept = append(kept, n)
	}
	return kept, excluded
}

type nodePauseRequest struct {
	IDs   []int  `json:"ids"`
	Until string `json:"until"` // 2006-01-02，空表示恢复下发
	Note  string `json:"note"`
}

// NodePause 暂停或恢复节点下发。暂停到 until 当天 0 点（服务器时区）自动恢复。
// POST /api/v1/nodes/pause
func NodePause(c *gin.Context) {
	var req nodePauseRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "请选择节点"})
		return
	}
	updates := map[string]any{"paused_until": nil, "pause_note": ""}
	msg := fmt.Sprintf("已恢复 %d 个节点的下发", len(req.IDs))
	if strings.TrimSpace(req.Until) != "" {
		until, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(req.Until), time.Local)
		if err != nil || !until.After(time.Now()) {
			c.JSON(400, gin.H{"code": "40000", "msg": "恢复日期需要是今天之后的日期"})
			return
		}
		note := strings.TrimSpace(req.Note)
		if len([]rune(note)) > 60 {
			note = string([]rune(note)[:60])
		}
		updates = map[string]any{"paused_until": until, "pause_note": note}
		msg = fmt.Sprintf("已暂停 %d 个节点，%s 起恢复下发", len(req.IDs), until.Format("01-02"))
	}
	if err := models.DB.Model(&models.Node{}).Where("id IN ?", req.IDs).Updates(updates).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "保存失败"})
		return
	}
	InvalidateOverview()
	c.JSON(200, gin.H{"code": "00000", "msg": msg})
}
