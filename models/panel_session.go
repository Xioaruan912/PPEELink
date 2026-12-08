package models

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"gorm.io/gorm"
)

// PanelSession is the server-side proof a signed JWT has been issued and has
// not been revoked. Store only the token digest; the JWT itself remains private.
type PanelSession struct {
	Digest    string    `gorm:"primaryKey;size:64" json:"-"`
	UserID    int       `gorm:"not null;index" json:"-"`
	AuthEpoch uint64    `gorm:"not null" json:"-"`
	ExpiresAt time.Time `gorm:"not null;index" json:"-"`
}

func PanelSessionDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

// PrepareRestoredSessions ensures an older backup cannot bring any session
// back to life. Also used to strip sessions from new backup snapshots.
func PrepareRestoredSessions(db *gorm.DB) error {
	if !db.Migrator().HasTable(&PanelSession{}) {
		return nil // Historical backups never held any valid PanelSession.
	}
	return db.Where("1 = 1").Delete(&PanelSession{}).Error
}
