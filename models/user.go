package models

import (
	"crypto/subtle"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// 角色：admin 管理全部；user 只能查看分配给自己的订阅。
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
	// DefaultPassword 仅用于识别和拒绝旧版内置密码；不再用于创建账户。
	DefaultPassword = "123456"
)

type User struct {
	ID                 int
	Username           string
	Password           string `json:"-"`
	Role               string
	Nickname           string
	Remark             string
	Disabled           bool          `gorm:"not null;default:false"`
	AuthEpoch          uint64        `gorm:"not null;default:0" json:"-"`
	MustChangePassword bool          `gorm:"not null;default:false"`
	Subscriptions      []Subcription `gorm:"many2many:user_subscriptions;" json:"-"`
}

// IsAdmin 旧数据的角色可能为空，按管理员处理以免升级后被锁在门外。
func (user *User) IsAdmin() bool {
	return user.Role == "" || strings.EqualFold(user.Role, RoleAdmin)
}

func passwordIsHashed(value string) bool {
	return strings.HasPrefix(value, "$2a$") || strings.HasPrefix(value, "$2b$") || strings.HasPrefix(value, "$2y$")
}

// MatchesPassword compares against a previously loaded account credential.
func (user *User) MatchesPassword(plain string) bool {
	if passwordIsHashed(user.Password) {
		return bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(plain)) == nil
	}
	return subtle.ConstantTimeCompare([]byte(user.Password), []byte(plain)) == 1
}

func HashPassword(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("password empty")
	}
	out, err := bcrypt.GenerateFromPassword([]byte(value), bcrypt.DefaultCost)
	return string(out), err
}

func (user *User) Create() error { // 创建用户
	hashed, err := HashPassword(user.Password)
	if err != nil {
		return err
	}
	user.Password = hashed
	return DB.Create(user).Error
}
func (user *User) Set(UpdateUser *User) error { // 设置用户
	updates := map[string]any{}
	if UpdateUser.Username != "" {
		updates["username"] = UpdateUser.Username
	}
	if UpdateUser.Password != "" {
		hashed, err := HashPassword(UpdateUser.Password)
		if err != nil {
			return err
		}
		updates["password"] = hashed
		// 改过密码即解除强制修改
		updates["must_change_password"] = false
	}
	if len(updates) == 0 {
		return nil
	}
	updates["auth_epoch"] = gorm.Expr("auth_epoch + 1")
	result := DB.Model(&User{}).Where("id = ?", user.ID).Updates(updates)
	if result.Error == nil && result.RowsAffected == 1 && UpdateUser.Password != "" {
		discardUsedBootstrap(user)
	}
	return result.Error
}
func (user *User) Verify() error { // 验证用户
	plain := user.Password
	if plain == DefaultPassword {
		return fmt.Errorf("legacy default password must be reset locally")
	}
	var stored User
	if err := DB.Where("username = ?", user.Username).First(&stored).Error; err != nil {
		return err
	}
	if stored.Disabled || !stored.MatchesPassword(plain) {
		return fmt.Errorf("account credentials rejected")
	}
	if !passwordIsHashed(stored.Password) {
		if hashed, err := HashPassword(plain); err == nil {
			// Do not overwrite a concurrent administrator reset.
			_ = DB.Model(&stored).Where("auth_epoch = ?", stored.AuthEpoch).Update("password", hashed).Error
		}
	}
	*user = stored
	return nil
}

func (user *User) Find() error { // 查找用户
	return DB.Where("username = ? ", user.Username).First(user).Error
}

func (user *User) All() ([]User, error) { // 获取所有用户
	var users []User
	err := DB.Find(&users).Error
	return users, err
}

func (user *User) Del() error { // 删除用户
	return DB.Delete(user).Error
}
