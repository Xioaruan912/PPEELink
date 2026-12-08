package models

import (
	// 用于将配置解析为结构体
	"crypto/rand"
	"encoding/hex"
	"log"
	"strings" // 用于处理逗号分隔的字符串
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Subcription 结构体
type Subcription struct {
	gorm.Model
	ID               int
	Name             string
	Config           string      `gorm:"type:text"` // Config 存储为 JSON 字符串
	NodeOrder        string      `gorm:"type:text"`
	Pipeline         string      `gorm:"type:text"`
	LastGoodSnapshot string      `gorm:"type:text" json:"-"`
	Token            string      `gorm:"type:text;index"` // 订阅链接身份令牌（随机生成，可重置）
	ExpiresAt        *time.Time  // 过期时间，nil 表示永不过期
	LastRemindedAt   *time.Time  `json:"lastRemindedAt"` // 上次到期/流量提醒时间（每天最多一次）
	Nodes            []Node      `gorm:"many2many:subcription_nodes;"`
	GroupRefs        []GroupNode `gorm:"many2many:subcription_groups;"` // 引用的分组（分组内节点变化时自动跟进）
	SubLogs          []SubLogs   `gorm:"foreignKey:SubcriptionID;"`
}

// Config 结构体，用于解析 Subcription.Config 字段的 JSON 内容
// 命名为 SubscriptionConfig 以避免与其他可能的 Config 冲突
type SubscriptionConfig struct { // <--- 这里重命名了
	Clash string `json:"clash"`
	Surge string `json:"surge"`
	Loon  string `json:"loon"`
	UDP   bool   `json:"udp"`
	Cert  bool   `json:"cert"`
}

// GenerateToken 生成随机订阅令牌（32 位十六进制）
func GenerateToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// 极罕见失败，退回时间戳哈希
		return hex.EncodeToString([]byte(time.Now().Format("20060102150405.000000000")))
	}
	return hex.EncodeToString(b)
}

// EnsureToken 确保订阅有令牌，没有则生成并保存
func (sub *Subcription) EnsureToken() error {
	if sub.ID == 0 {
		return nil
	}
	if sub.Token != "" {
		return nil
	}
	sub.Token = GenerateToken()
	return DB.Model(sub).Update("token", sub.Token).Error
}

// Add 添加订阅
func (sub *Subcription) Add() error {
	// 在创建订阅时，如果 sub.Nodes 已经被前端填充并排序，可以将其名称转换为 NodeOrder 字符串
	if len(sub.Nodes) > 0 {
		names := make([]string, len(sub.Nodes))
		for i, node := range sub.Nodes {
			names[i] = node.Name
		}
		sub.NodeOrder = strings.Join(names, ",")
	}
	// 生成订阅令牌
	if sub.Token == "" {
		sub.Token = GenerateToken()
	}

	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit("Nodes", "GroupRefs", "SubLogs").Create(sub).Error; err != nil {
			return err
		}
		if err := tx.Model(sub).Association("Nodes").Replace(sub.Nodes); err != nil {
			return err
		}
		return tx.Model(sub).Association("GroupRefs").Replace(sub.GroupRefs)
	})
}

// Membership changes and policy edits become visible as one version; an edit
// does not overwrite independently rotated tokens or changed expiry dates.
func (sub *Subcription) Update(next *Subcription) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var current Subcription
		q := tx
		if sub.ID != 0 {
			q = q.Where("id = ?", sub.ID)
		} else {
			q = q.Where("name = ?", sub.Name)
		}
		if err := q.First(&current).Error; err != nil {
			return err
		}
		names := make([]string, 0, len(next.Nodes))
		for _, n := range next.Nodes {
			names = append(names, n.Name)
		}
		if err := tx.Model(&current).Updates(map[string]any{"name": next.Name, "config": next.Config, "pipeline": next.Pipeline, "last_good_snapshot": next.LastGoodSnapshot, "node_order": strings.Join(names, ",")}).Error; err != nil {
			return err
		}
		if err := tx.Model(&current).Association("Nodes").Replace(next.Nodes); err != nil {
			return err
		}
		return tx.Model(&current).Association("GroupRefs").Replace(next.GroupRefs)
	})
}

// Find 查找订阅 (通常用于获取单个订阅的详细信息，包括其关联节点和日志)
func (sub *Subcription) Find() error {
	// 使用 Preload 加载 Nodes 和 SubLogs 关联数据
	if err := DB.Preload("Nodes").Preload("SubLogs").Where("id = ? or name = ?", sub.ID, sub.Name).First(sub).Error; err != nil {
		return err
	}
	// 根据 NodeOrder 字段重新排序 Nodes
	if sub.NodeOrder != "" && len(sub.Nodes) > 0 {
		orderedNames := strings.Split(sub.NodeOrder, ",")
		nodeMap := make(map[string]Node)
		for _, node := range sub.Nodes {
			nodeMap[node.Name] = node
		}

		var reorderedNodes []Node
		for _, name := range orderedNames {
			trimmedName := strings.TrimSpace(name)
			if node, ok := nodeMap[trimmedName]; ok {
				reorderedNodes = append(reorderedNodes, node)
			}
		}
		sub.Nodes = reorderedNodes
	}

	return nil
}

// FindByToken 按令牌直接查找订阅（大小写不敏感），不预加载节点与访问日志。
func FindSubscriptionByToken(token string) (*Subcription, error) {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var sub Subcription
	// The default SQL logger interpolates bind values on errors and slow SQL.
	// This public lookup must not put a subscription credential in server logs.
	lookup := DB.Session(&gorm.Session{Logger: DB.Logger.LogMode(logger.Silent)})
	if err := lookup.Where("lower(token) = ?", token).First(&sub).Error; err != nil {
		return nil, err
	}
	return &sub, nil
}

// EnsureAllTokens 给缺少令牌的老订阅补齐令牌，启动时调用一次。
func EnsureAllTokens() {
	var subs []Subcription
	if err := DB.Where("token IS NULL OR token = ''").Find(&subs).Error; err != nil {
		log.Println("补齐订阅令牌失败:", err)
		return
	}
	for i := range subs {
		_ = subs[i].EnsureToken()
	}
}

// List 订阅列表 (返回所有订阅，并加载其关联节点和日志，按指定顺序)
func (sub *Subcription) List() ([]Subcription, error) {
	var subs []Subcription
	err := DB.Preload("Nodes").Preload("SubLogs").Find(&subs).Error // 预加载所有关联
	if err != nil {
		return nil, err
	}

	for i := range subs {
		// 确保老数据有令牌（惰性生成并落库）
		_ = subs[i].EnsureToken()
		// 根据 NodeOrder 字段重新排序每个订阅的 Nodes
		if subs[i].NodeOrder != "" && len(subs[i].Nodes) > 0 {
			orderedNames := strings.Split(subs[i].NodeOrder, ",")
			nodeMap := make(map[string]Node) // 用于快速查找节点对象
			for _, node := range subs[i].Nodes {
				nodeMap[node.Name] = node
			}

			var reorderedNodes []Node
			for _, name := range orderedNames {
				trimmedName := strings.TrimSpace(name)
				if node, ok := nodeMap[trimmedName]; ok {
					reorderedNodes = append(reorderedNodes, node)
				}
			}
			subs[i].Nodes = reorderedNodes
		}
	}
	return subs, nil
}

// IPlogUpdate 更新订阅日志 (与节点排序无关，保持不变)
func (sub *Subcription) IPlogUpdate() error {
	return DB.Model(sub).Association("SubLogs").Replace(&sub.SubLogs)
}

// Del 删除订阅 (与节点排序无关，保持不变)
func (sub *Subcription) Del() error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(sub).Association("Nodes").Clear(); err != nil {
			return err
		}
		if err := tx.Model(sub).Association("GroupRefs").Clear(); err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", sub.ID).Delete(&SubscriptionArtifactPointer{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", sub.ID).Delete(&SubscriptionArtifact{}).Error; err != nil {
			return err
		}
		return tx.Delete(sub).Error
	})
}
