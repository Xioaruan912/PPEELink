package models

// ProxyTrafficReceipt is the durable high-water mark for one sequential Agent
// stream. It is committed in the same transaction as traffic and account usage.
type ProxyTrafficReceipt struct {
	ID       uint   `gorm:"primaryKey"`
	ServerID uint   `gorm:"uniqueIndex:idx_proxy_traffic_receipt,priority:1;not null"`
	StreamID string `gorm:"size:32;uniqueIndex:idx_proxy_traffic_receipt,priority:2;not null"`
	Sequence int64
	Checksum string `gorm:"size:64;not null"`
	Day      string `gorm:"size:10;not null"`
}
