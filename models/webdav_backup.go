package models

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"ppeelink/internal/backupcrypto"
)

// WebDAVBackupSetting 保存 WebDAV 云端自动备份配置（支持坚果云、Alist、Nextcloud、群晖等）。
type WebDAVBackupSetting struct {
	ID      uint   `gorm:"primaryKey" json:"id"`
	Enabled bool   `json:"enabled"`
	Preset  string `gorm:"size:32;default:'jianguoyun'" json:"preset"`
	URL     string `gorm:"size:512" json:"url"`
	// Legacy read-only columns: migration clears them in the same transaction
	// that writes the encrypted value. Normal writes must never populate them.
	Username         string     `gorm:"size:256" json:"-"`
	CredentialCipher string     `gorm:"type:text" json:"-"`
	Password         string     `gorm:"size:512" json:"-"`
	RemoteDir        string     `gorm:"size:256;default:'ppeelink-backups'" json:"remoteDir"`
	Schedule         string     `gorm:"size:32;default:'daily'" json:"schedule"`
	KeepCount        int        `gorm:"default:7" json:"keepCount"`
	LastStatus       string     `gorm:"size:32" json:"lastStatus"`
	LastError        string     `gorm:"size:512" json:"lastError"`
	LastFile         string     `gorm:"size:256" json:"lastFile"`
	LastBackupAt     *time.Time `json:"lastBackupAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

func (WebDAVBackupSetting) TableName() string {
	return "webdav_backup_settings"
}

// GetOrCreateWebDAVBackupSetting 返回唯一的 WebDAV 备份配置记录。
func GetOrCreateWebDAVBackupSetting() (*WebDAVBackupSetting, error) {
	var cfg WebDAVBackupSetting
	if err := DB.First(&cfg).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		cfg = WebDAVBackupSetting{
			Enabled:   false,
			Preset:    "jianguoyun",
			URL:       "https://dav.jianguoyun.com/dav/",
			RemoteDir: "ppeelink-backups",
			Schedule:  "daily",
			KeepCount: 7,
		}
		if createErr := DB.Create(&cfg).Error; createErr != nil {
			return nil, createErr
		}
	}
	return &cfg, nil
}

type WebDAVLogin struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (v WebDAVLogin) Encrypt(key backupcrypto.Key) (string, error) {
	if v == (WebDAVLogin{}) {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return key.SealCredential(raw)
}

// Never fall back to the legacy columns for network access.
func (cfg *WebDAVBackupSetting) Login() (WebDAVLogin, error) {
	if cfg.Username != "" || cfg.Password != "" {
		return WebDAVLogin{}, errors.New("旧 WebDAV 凭据尚未迁移；请配置 PPEELINK_BACKUP_KEY_FILE 并重启")
	}
	if cfg.CredentialCipher == "" {
		return WebDAVLogin{}, nil
	}
	key, err := backupcrypto.LoadKey()
	if err != nil {
		return WebDAVLogin{}, err
	}
	raw, err := key.OpenCredential(cfg.CredentialCipher)
	if err != nil {
		return WebDAVLogin{}, err
	}
	var value WebDAVLogin
	if err := json.Unmarshal(raw, &value); err != nil {
		return WebDAVLogin{}, errors.New("WebDAV 凭据格式无效")
	}
	return value, nil
}

// MigrateLegacyWebDAVCredentials is safe to retry after the operator provisions
// the key. An absent/wrong key never clears or overwrites a credential.
func MigrateLegacyWebDAVCredentials(db *gorm.DB) error {
	if !db.Migrator().HasTable(&WebDAVBackupSetting{}) {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []WebDAVBackupSetting
		if err := tx.Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			// Historic clients could store Basic Auth in the URL. Never echo
			// or copy it verbatim into a newly exported DB.
			cleanURL := row.URL
			u, parseErr := url.Parse(strings.TrimSpace(row.URL))
			if parseErr != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
				return errors.New("旧 WebDAV 地址无效或包含查询信息；请先改用不含敏感参数的地址")
			}
			hadUserInfo := u.User != nil
			if hadUserInfo {
				user, pass := u.User.Username(), ""
				if p, ok := u.User.Password(); ok {
					pass = p
				}
				if (row.Username != "" && user != "" && user != row.Username) || (row.Password != "" && pass != "" && pass != row.Password) {
					return errors.New("WebDAV 地址与登录字段中的凭据冲突，未覆盖原设置")
				}
				if row.Username == "" {
					row.Username = user
				}
				if row.Password == "" {
					row.Password = pass
				}
				u.User = nil
				cleanURL = u.String()
			}
			if row.Username == "" && row.Password == "" && !hadUserInfo {
				if _, err := row.Login(); err != nil {
					return err
				}
				continue
			}
			if row.CredentialCipher != "" {
				return errors.New("检测到冲突的 WebDAV 凭据，未覆盖原设置")
			}
			key, err := backupcrypto.LoadKey()
			if err != nil {
				return err
			}
			protected, err := (WebDAVLogin{row.Username, row.Password}).Encrypt(key)
			if err != nil {
				return err
			}
			if err := tx.Model(&row).Updates(map[string]any{"credential_cipher": protected, "username": "", "password": "", "url": cleanURL, "last_error": ""}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
