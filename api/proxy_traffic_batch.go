package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"ppeelink/models"
	"ppeelink/xraycore"

	"gorm.io/gorm"
)

var errInvalidAccountTrafficBatch = errors.New("invalid account traffic batch")

// Keep the original rule: use the panel's local day on first acceptance. The
// recorded sequence prevents retries from affecting any other accounting day.
func applyAccountTrafficBatch(tx *gorm.DB, serverID uint, day string, b *xraycore.AccountTrafficBatch) error {
	stream, err := hex.DecodeString(b.StreamID)
	if err != nil || len(stream) != 16 || b.StreamID != hex.EncodeToString(stream) || b.Sequence < 1 || len(b.Counters) == 0 {
		return errInvalidAccountTrafficBatch
	}
	for email, c := range b.Counters {
		if _, ok := userIDFromEmail(email); !ok || c.Up < 0 || c.Down < 0 || c.Up > 1<<60 || c.Down > 1<<60 {
			return errInvalidAccountTrafficBatch
		}
	}
	payload, err := json.Marshal(b.Counters)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	checksum := hex.EncodeToString(sum[:])
	var receipt models.ProxyTrafficReceipt
	err = tx.Where("server_id = ? AND stream_id = ?", serverID, b.StreamID).First(&receipt).Error
	if err == nil {
		if b.Sequence < receipt.Sequence {
			return nil
		}
		if b.Sequence == receipt.Sequence {
			if checksum != receipt.Checksum {
				return fmt.Errorf("%w: counters changed for an acknowledged batch", errInvalidAccountTrafficBatch)
			}
			return nil
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}

	for email, c := range b.Counters {
		userID, _ := userIDFromEmail(email)
		if err := models.AddProxyTraffic(tx, day, userID, serverID, c.Up, c.Down); err != nil {
			return err
		}
	}
	receipt.ServerID, receipt.StreamID = serverID, b.StreamID
	receipt.Sequence, receipt.Checksum, receipt.Day = b.Sequence, checksum, day
	if receipt.ID == 0 {
		return tx.Create(&receipt).Error
	}
	return tx.Model(&receipt).Updates(map[string]any{"sequence": receipt.Sequence, "checksum": receipt.Checksum, "day": receipt.Day}).Error
}
