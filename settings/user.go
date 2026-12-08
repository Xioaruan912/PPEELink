package settings

import (
	"errors"
	"strings"

	"ppeelink/models"
)

// ResetUser changes only the named administrator, preserving accounts and
// subscription assignments. This is also the local recovery for pre-upgrade
// installations that still use the legacy built-in password.
func ResetUser(username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || len(password) < 12 || len(password) > 72 ||
		password == models.DefaultPassword || strings.EqualFold(password, username) {
		return errors.New("请指定现有管理员账号及 12–72 字节的新密码（不能与用户名相同）")
	}
	user := &models.User{Username: username}
	if err := user.Find(); err != nil || !user.IsAdmin() || user.Disabled {
		return errors.New("未找到指定的启用中管理员")
	}
	return user.Set(&models.User{Password: password})
}
