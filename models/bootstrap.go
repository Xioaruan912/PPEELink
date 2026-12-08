package models

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/gorm"
)

const BootstrapPasswordFile = "./db/initial-admin-password"

// EnsureInitialAdmin is only for an empty database. Existing users and their
// credentials are never changed by start-up. The initial secret is never logged.
func EnsureInitialAdmin(db *gorm.DB, passwordFile string) (bool, error) {
	var count int64
	if err := db.Model(&User{}).Count(&count).Error; err != nil || count != 0 {
		return false, err
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false, errors.New("无法生成初始管理员凭据")
	}
	password := base64.RawURLEncoding.EncodeToString(raw[:])
	hashed, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	created := false
	err = db.Transaction(func(tx *gorm.DB) error {
		result := tx.Exec(`INSERT INTO users (username, password, role, nickname, must_change_password)
SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`, "admin", hashed, RoleAdmin, "管理员", true)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		// Write while the empty-database initialization is serialized. A stale
		// file left by an interrupted startup is replaced with new randomness.
		if err := writeBootstrapPassword(passwordFile, password); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created && err == nil, err
}

func writeBootstrapPassword(path, password string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".initial-admin-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	_, writeErr := tmp.WriteString(password + "\n")
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// discardUsedBootstrap removes only the bootstrap secret for this exact account.
// A stale bootstrap file never changes another administrator's password.
func discardUsedBootstrap(user *User) {
	if !user.IsAdmin() || !user.MustChangePassword {
		return
	}
	info, err := os.Lstat(BootstrapPasswordFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 96 {
		return
	}
	raw, err := os.ReadFile(BootstrapPasswordFile)
	if err != nil || !user.MatchesPassword(strings.TrimSuffix(string(raw), "\n")) {
		return
	}
	_ = os.Remove(BootstrapPasswordFile)
}
