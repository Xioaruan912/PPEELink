// Package backupcrypto handles the independently provisioned WebDAV key. Never
// generate a replacement at startup: old archives would silently become unreadable.
package backupcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const KeyFileEnv = "PPEELINK_BACKUP_KEY_FILE"
const ArchiveHeader = "PPEELINK-BACKUP\x00\x01"
const credentialHeader = "PPEELINK-DAV\x00\x01"

type Key [32]byte

func LoadKey() (key Key, err error) {
	filename := strings.TrimSpace(os.Getenv(KeyFileEnv))
	if !filepath.IsAbs(filename) {
		return key, errors.New("请设置 PPEELINK_BACKUP_KEY_FILE 指向独立备份密钥文件的绝对路径")
	}
	f, err := os.Open(filename)
	if err != nil {
		return key, errors.New("无法读取 PPEELINK_BACKUP_KEY_FILE")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 129))
	decoded, decodeErr := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(raw) > 128 || decodeErr != nil || len(decoded) != len(key) {
		return key, errors.New("备份密钥文件必须是 32 个随机字节的标准 Base64 编码")
	}
	copy(key[:], decoded)
	return key, nil
}

// Separate archive and credential subkeys. Authenticate the version and type.
func (k Key) aead(header string) (cipher.AEAD, error) {
	m := hmac.New(sha256.New, k[:])
	m.Write([]byte(header))
	block, err := aes.NewCipher(m.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (k Key) seal(header string, data []byte) ([]byte, error) {
	a, err := k.aead(header)
	if err != nil {
		return nil, err
	}
	return a.Seal([]byte(header), nil, data, []byte(header)), nil
}

func (k Key) open(header string, data []byte) ([]byte, error) {
	a, err := k.aead(header)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(data, []byte(header)) || len(data) < len(header)+a.Overhead() {
		return nil, errors.New("加密备份或凭据的格式无效")
	}
	plain, err := a.Open(nil, nil, data[len(header):], []byte(header))
	if err != nil {
		return nil, errors.New("备份或凭据认证失败：请核对独立密钥和文件完整性")
	}
	return plain, nil
}

func (k Key) SealArchive(data []byte) ([]byte, error) { return k.seal(ArchiveHeader, data) }
func (k Key) OpenArchive(data []byte) ([]byte, error) { return k.open(ArchiveHeader, data) }

func (k Key) SealCredential(data []byte) (string, error) {
	raw, err := k.seal(credentialHeader, data)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

func (k Key) OpenCredential(text string) ([]byte, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil {
		return nil, errors.New("WebDAV 凭据格式无效")
	}
	return k.open(credentialHeader, raw)
}
