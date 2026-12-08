package models

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func TestBootstrapCreatesDifferentPrivateCredentialsAndPreservesExistingUsers(t *testing.T) {
	var initial []string
	for range 2 {
		dir := t.TempDir()
		db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "test.db")), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		if err := db.AutoMigrate(&User{}); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "initial-admin-password")
		if created, err := EnsureInitialAdmin(db, path); err != nil || !created {
			t.Fatalf("initialization failed: %v", err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("bootstrap password file is not private")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		password := strings.TrimSuffix(string(raw), "\n")
		if len(password) != 43 || password == DefaultPassword {
			t.Fatal("invalid generated credential")
		}
		initial = append(initial, password)
		var user User
		if err := db.First(&user).Error; err != nil {
			t.Fatal(err)
		}
		if !user.IsAdmin() || !user.MustChangePassword || bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)) != nil {
			t.Fatal("generated bootstrap did not create a change-required administrator")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if created, err := EnsureInitialAdmin(db, path); err != nil || created {
			t.Fatalf("existing user must not be changed: %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("restarting existing instance recreated a bootstrap credential")
		}
	}
	if initial[0] == initial[1] {
		t.Fatal("new instances got the same credential")
	}
}

func TestBootstrapRollsBackWhenPrivateCredentialCannotBeStored(t *testing.T) {
	dir := t.TempDir()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&User{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "missing-dir", "initial-admin-password")
	if created, err := EnsureInitialAdmin(db, path); err == nil || created {
		t.Fatal("bootstrap must fail when private credential cannot be stored")
	}
	var users int64
	if err := db.Model(&User{}).Count(&users).Error; err != nil || users != 0 {
		t.Fatal("failed bootstrap persisted an inaccessible admin account")
	}
}
