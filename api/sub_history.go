package api

import (
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"ppeelink/models"
	"strconv"
	"time"
)

// Whitelist projection, not the artifact model: payloads, URLs, hashes,
// arbitrary report text and both old and new credentials never leave the DB.
type artifactChange struct {
	Previous  uint `json:"previous"`
	SizeDelta int  `json:"sizeDelta"`
	Content   bool `json:"content"`
	Inputs    bool `json:"inputs"`
	Template  bool `json:"template"`
	Rules     bool `json:"rules"`
}
type artifactSummary struct {
	ID         uint            `json:"id"`
	Client     string          `json:"client"`
	CreatedAt  time.Time       `json:"createdAt"`
	Bytes      int             `json:"bytes"`
	Current    bool            `json:"current"`
	Structure  string          `json:"structure"`
	EgressTest string          `json:"egressTest"`
	Change     *artifactChange `json:"change,omitempty"`
}

func SubscriptionHistory(c *gin.Context) {
	id, e := strconv.Atoi(c.Query("id"))
	if e != nil || id < 1 {
		c.JSON(400, gin.H{"msg": "订阅编号无效"})
		return
	}
	rows := []artifactSummary{}
	err := models.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		var sub models.Subcription
		if e := tx.Select("id").First(&sub, id).Error; e != nil {
			return e
		}
		var a []models.SubscriptionArtifact
		if e := tx.Select("id", "client", "created_at", "byte_size", "content_checksum", "input_digest", "rules_checksum", "template_checksum", "validation_status").Where("subscription_id = ?", id).Order("id DESC").Limit(128).Find(&a).Error; e != nil {
			return e
		}
		var ptr []models.SubscriptionArtifactPointer
		if e := tx.Select("client", "last_known_good_artifact_id").Where("subscription_id = ?", id).Find(&ptr).Error; e != nil {
			return e
		}
		current := map[string]uint{}
		for _, p := range ptr {
			current[p.Client] = p.LastKnownGoodArtifactID
		}
		prev := map[string]int{}
		for _, v := range a {
			structure := "legacy"
			if v.ValidationStatus == "structure-valid" {
				structure = "valid"
			}
			// No historical writer ran an egress test, regardless of legacy TestStatus.
			row := artifactSummary{ID: v.ID, Client: v.Client, CreatedAt: v.CreatedAt, Bytes: v.ByteSize, Current: current[v.Client] == v.ID, Structure: structure, EgressTest: "not-run"}
			if i, ok := prev[v.Client]; ok {
				newer := a[i]
				rows[i].Change = &artifactChange{Previous: v.ID, SizeDelta: newer.ByteSize - v.ByteSize, Content: newer.ContentChecksum != v.ContentChecksum, Inputs: newer.InputDigest != v.InputDigest, Template: newer.TemplateChecksum != v.TemplateChecksum, Rules: newer.RulesChecksum != v.RulesChecksum}
			}
			prev[v.Client] = len(rows)
			rows = append(rows, row)
		}
		return nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(404, gin.H{"msg": "订阅不存在"})
		return
	}
	if err != nil {
		c.JSON(500, gin.H{"msg": "读取版本历史失败"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"code": "00000", "data": rows})
}
