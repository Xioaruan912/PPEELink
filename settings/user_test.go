package settings

import (
	"path/filepath"
	"testing"

	"ppeelink/models"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestResetUserKeepsOtherAccountsAndAssignments(t *testing.T) {
	old := models.DB
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "settings.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	models.DB = db
	t.Cleanup(func() {
		models.DB = old
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(&models.User{}); err != nil {
		t.Fatal(err)
	}
	admin := &models.User{Username: "administrator", Role: models.RoleAdmin, Password: "synthetic-old-password"}
	viewer := &models.User{Username: "viewer", Role: models.RoleUser, Password: "synthetic-viewer-password"}
	for _, user := range []*models.User{admin, viewer} {
		if err := user.Create(); err != nil {
			t.Fatal(err)
		}
	}
	sub := models.Subcription{Name: "fixture-subscription"}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(viewer).Association("Subscriptions").Append(&sub); err != nil {
		t.Fatal(err)
	}
	for _, username := range []string{"missing-user", "viewer"} {
		if err := ResetUser(username, "synthetic-new-password"); err == nil {
			t.Fatal("reset must target an existing administrator")
		}
	}
	if err := ResetUser(admin.Username, "synthetic-new-password"); err != nil {
		t.Fatal(err)
	}
	check := &models.User{Username: admin.Username, Password: "synthetic-new-password"}
	if err := check.Verify(); err != nil || check.ID != admin.ID || check.AuthEpoch != admin.AuthEpoch+1 {
		t.Fatal("reset did not update the original administrator in place")
	}
	check = &models.User{Username: viewer.Username, Password: "synthetic-viewer-password"}
	if err := check.Verify(); err != nil || check.ID != viewer.ID {
		t.Fatal("reset unexpectedly modified another account")
	}
	if count := db.Model(check).Association("Subscriptions").Count(); count != 1 {
		t.Fatal("reset did not preserve subscription assignments")
	}
}
