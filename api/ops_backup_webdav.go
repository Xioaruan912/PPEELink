package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"ppeelink/internal/backupcrypto"
	"ppeelink/models"
)

var fullRestoreMu sync.Mutex
var webDAVBackupMu sync.Mutex

const maxFullArchive = 256 << 20
const maxTemplateEntry = 16 << 20
const maxTemplateTotal = 128 << 20
const maxTemplateCount = 2048
const encryptedSuffix = ".tar.gz.enc"

func readWebDAVBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文件超过支持的备份大小")
	}
	return data, nil
}

// Run all migrations/validation on the private copy, never the live restore
// target. Repack after redaction so retired rows are not left on free pages.
func prepareSnapshotDB(filename string) error {
	db, err := gorm.Open(sqlite.Open(filename), &gorm.Config{})
	if err != nil {
		return errors.New("无法打开备份数据库")
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	var integrity string
	if err := db.Raw("PRAGMA integrity_check").Scan(&integrity).Error; err != nil || integrity != "ok" {
		return errors.New("备份数据库完整性校验失败")
	}
	if !db.Migrator().HasTable(&models.User{}) {
		return errors.New("备份数据库缺少用户表")
	}
	if err := db.Exec("PRAGMA secure_delete=ON").Error; err != nil {
		return err
	}
	if err := db.AutoMigrate(&models.WebDAVBackupSetting{}); err != nil {
		return err
	}
	if err := models.MigrateLegacyWebDAVCredentials(db); err != nil {
		return err
	}
	if err := models.PrepareRestoredSessions(db); err != nil {
		return err
	}
	if err := db.Exec("VACUUM").Error; err != nil {
		return err
	}
	return db.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error
}

// A local manual download remains an explicitly unencrypted archive. The WebDAV
// uploader below requires a key and never accepts this format as upload input.
func buildFullBackupArchiveBytes() ([]byte, error) {
	dir, err := os.MkdirTemp("", "ppeelink-full-backup-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	snapshot := filepath.Join(dir, "ppeelink.db")
	if err := models.DB.Exec("VACUUM INTO ?", snapshot).Error; err != nil {
		return nil, fmt.Errorf("数据库快照失败: %w", err)
	}
	if err := prepareSnapshotDB(snapshot); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(filename, name string, limit int64) (int64, error) {
		f, err := os.Open(filename)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() || info.Size() > limit {
			return 0, errors.New("备份条目类型或大小不受支持")
		}
		if keyFile := strings.TrimSpace(os.Getenv(backupcrypto.KeyFileEnv)); keyFile != "" {
			if ki, e := os.Stat(keyFile); e == nil && os.SameFile(ki, info) {
				return 0, errors.New("独立备份密钥不可存放在备份目录内")
			}
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return 0, err
		}
		hdr.Name = name
		if err := tw.WriteHeader(hdr); err != nil {
			return 0, err
		}
		return io.CopyN(tw, f, info.Size())
	}
	if _, err := add(snapshot, "db/ppeelink.db", maxFullArchive); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(baseTemplateDir)
	if err != nil {
		return nil, err
	}
	var total int64
	count := 0
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if count >= maxTemplateCount {
			return nil, errors.New("模板数量超过上限")
		}
		n, err := add(filepath.Join(baseTemplateDir, e.Name()), "template/"+e.Name(), min(maxTemplateTotal-total, maxTemplateEntry))
		if err != nil {
			return nil, err
		}
		total += n
		count++
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > maxFullArchive {
		return nil, errors.New("压缩后备份文件超过上限")
	}
	return buf.Bytes(), nil
}

// restoreFullBackupFromArchive 校验并原地恢复完整 tar.gz 备份（自动保留恢复前安全副本）。
func restoreFullBackupFromArchive(archiveBytes []byte) (int, error) {
	fullRestoreMu.Lock()
	defer fullRestoreMu.Unlock()

	tmpDir, err := os.MkdirTemp("", "ppeelink-restore-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmpDir)

	gz, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return 0, fmt.Errorf("无法解压备份文件（需为 .tar.gz 格式）: %w", err)
	}
	defer gz.Close()

	// Limit expanded bytes including padding and unrecognized tar entries.
	budget := &io.LimitedReader{R: gz, N: maxFullArchive + maxTemplateTotal + (8 << 20) + 1}
	tr := tar.NewReader(budget)
	var extractedDB string
	extractedTemplates := map[string][]byte{}
	var templateTotal int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, errors.New("读取压缩包失败")
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		switch {
		case name == "db/ppeelink.db":
			if extractedDB != "" || hdr.Size > maxFullArchive {
				return 0, errors.New("数据库条目重复或过大")
			}
			dst := filepath.Join(tmpDir, "ppeelink.db")
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return 0, err
			}
			_, copyErr := io.CopyN(f, tr, hdr.Size)
			closeErr := f.Close()
			if copyErr != nil || closeErr != nil {
				return 0, errors.New("写入临时数据库失败")
			}
			extractedDB = dst
		case strings.HasPrefix(name, "template/"):
			base := strings.TrimPrefix(name, "template/")
			if _, err := safeFilePath(base); err != nil || path.Base(base) != base {
				return 0, errors.New("无效的模板名")
			}
			if _, duplicate := extractedTemplates[base]; duplicate || len(extractedTemplates) >= maxTemplateCount || hdr.Size > maxTemplateEntry || templateTotal+hdr.Size > maxTemplateTotal {
				return 0, errors.New("模板重复或超过大小/数量上限")
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return 0, err
			}
			extractedTemplates[base] = data
			templateTotal += hdr.Size
		}
	}
	if _, err := io.Copy(io.Discard, budget); err != nil || budget.N == 0 {
		return 0, errors.New("压缩文件损坏或超过解压上限")
	}
	if extractedDB == "" {
		return 0, errors.New("备份包中未找到 db/ppeelink.db")
	}
	if err := prepareSnapshotDB(extractedDB); err != nil {
		return 0, err
	}
	if err := os.MkdirAll("./db", 0700); err != nil {
		return 0, err
	}
	safetyBak := filepath.Join("./db", "ppeelink.db.pre-restore-"+time.Now().UTC().Format("20060102-150405.000000000")+".bak")
	// Reserve the file privately before SQLite writes any sensitive content.
	bak, err := os.OpenFile(safetyBak, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	if err := bak.Close(); err != nil {
		return 0, err
	}
	if err := models.DB.Exec("VACUUM INTO ?", safetyBak).Error; err != nil {
		return 0, errors.New("恢复前安全副本创建失败，未覆盖当前数据库")
	}
	// Stage in the target directory; never overwrite a predictable temporary name.
	src, err := os.Open(extractedDB)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	next, err := os.CreateTemp("./db", ".ppeelink-restoring-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(next.Name())
	_, copyErr := io.Copy(next, src)
	syncErr := next.Sync()
	closeErr := next.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		return 0, errors.New("写入恢复文件失败")
	}
	models.CloseSqlite()
	// A lingering WAL/SHM may belong to a writer in another process. Never
	// discard it or attach it to the replacement database.
	for _, sidecar := range []string{"./db/ppeelink.db-wal", "./db/ppeelink.db-shm", "./db/ppeelink.db-journal"} {
		if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
			_ = models.ReopenSqlite()
			return 0, errors.New("数据库仍有日志或活动连接，未替换；请在维护窗口重试")
		}
	}
	if err := os.Rename(next.Name(), "./db/ppeelink.db"); err != nil {
		_ = models.ReopenSqlite()
		return 0, err
	}
	if err := models.ReopenSqlite(); err != nil {
		return 0, fmt.Errorf("恢复后重连数据库失败: %w", err)
	}

	// 恢复模板文件
	restoredTemplates := 0
	for name, content := range extractedTemplates {
		dstPath, err := safeFilePath(name)
		if err != nil || atomicWrite(dstPath, string(content)) != nil {
			return restoredTemplates, errors.New("数据库已恢复，但模板写入未全部完成；请检查模板目录后重试")
		}
		restoredTemplates++
	}

	return restoredTemplates, nil
}

// ConfigBackupFullRestore accepts local .tar.gz or encrypted .tar.gz.enc snapshots.
// POST /api/v1/ops/backup/full/restore
func ConfigBackupFullRestore(c *gin.Context) {
	var raw []byte
	var filename string
	var err error
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxFullArchive+(1<<20))
	if fh, ferr := c.FormFile("file"); ferr == nil && fh != nil {
		filename = fh.Filename
		f, oerr := fh.Open()
		if oerr != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": "读取上传文件失败"})
			return
		}
		defer f.Close()
		raw, err = readWebDAVBounded(f, maxFullArchive+1024)
	} else {
		raw, err = readWebDAVBounded(c.Request.Body, maxFullArchive+1024)
	}
	if err != nil || len(raw) == 0 {
		c.JSON(400, gin.H{"code": "40000", "msg": "请上传有效且未超限的 .tar.gz 或 .tar.gz.enc 完整备份"})
		return
	}

	isEncrypted := strings.HasSuffix(strings.ToLower(filename), ".enc") || bytes.HasPrefix(raw, []byte(backupcrypto.ArchiveHeader))
	if isEncrypted {
		key, kerr := backupcrypto.LoadKey()
		if kerr != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": kerr.Error()})
			return
		}
		raw, err = key.OpenArchive(raw)
		if err != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
			return
		}
	}
	tplCount, err := restoreFullBackupFromArchive(raw)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"msg":  fmt.Sprintf("整机备份已恢复（同时恢复 %d 个模板，恢复前自动备份已留存）", tplCount),
		"data": gin.H{"templates": tplCount},
	})
}

// ---- Pure-Go WebDAV Client (坚果云 / Alist / Nextcloud / Synology) ----

type webdavClient struct {
	baseURL  string
	username string
	password string
	dir      string
	http     *http.Client
}

type WebDAVRemoteFile struct {
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	LastModified string `json:"lastModified"`
}

// A saved login belongs to its endpoint; a target change requires a new password.
func canonicalDAVURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", errors.New("WebDAV 地址须为 HTTP(S)，不可嵌入账号、密码、查询串或片段")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func newWebDAVClient(cfg *models.WebDAVBackupSetting) (*webdavClient, error) {
	if _, err := backupcrypto.LoadKey(); err != nil {
		return nil, err
	}
	login, err := cfg.Login()
	if err != nil {
		return nil, err
	}
	return webDAVClientFor(cfg, login)
}

func webDAVClientFor(cfg *models.WebDAVBackupSetting, login models.WebDAVLogin) (*webdavClient, error) {
	endpoint, err := canonicalDAVURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(endpoint)
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && login != (models.WebDAVLogin{}) && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("使用 WebDAV 凭据需 HTTPS（本机回环地址除外）")
	}
	dir := strings.Trim(strings.TrimSpace(cfg.RemoteDir), "/")
	if dir == "" {
		dir = "ppeelink-backups"
	}
	for _, part := range strings.Split(dir, "/") {
		if part == "." || part == ".." {
			return nil, errors.New("WebDAV 目录不允许 . 或 ..")
		}
	}
	return &webdavClient{baseURL: endpoint, username: login.Username, password: login.Password, dir: dir,
		http: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (w *webdavClient) do(method, fullURL string, body io.Reader, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if w.username != "" || w.password != "" {
		req.SetBasicAuth(w.username, w.password)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return w.http.Do(req)
}

func (w *webdavClient) dirURL() string {
	parts := strings.Split(w.dir, "/")
	escaped := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			escaped = append(escaped, url.PathEscape(p))
		}
	}
	if len(escaped) == 0 {
		return w.baseURL + "/"
	}
	return w.baseURL + "/" + strings.Join(escaped, "/") + "/"
}

func (w *webdavClient) ensureDir() error {
	parts := strings.Split(w.dir, "/")
	cur := w.baseURL
	for _, p := range parts {
		if p == "" {
			continue
		}
		cur += "/" + url.PathEscape(p)
		resp, err := w.do("MKCOL", cur+"/", nil, nil)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		// 201 Created; 405 Method Not Allowed when the directory already exists.
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("WebDAV 鉴权失败 (HTTP %d)，坚果云请使用「应用密码」", resp.StatusCode)
		}
		if (resp.StatusCode < 200 || resp.StatusCode >= 300) && resp.StatusCode != 405 {
			return fmt.Errorf("创建远端目录失败 (HTTP %d)", resp.StatusCode)
		}
	}
	return nil
}

func (w *webdavClient) testConnection() error {
	resp, err := w.do("PROPFIND", w.baseURL+"/", nil, map[string]string{"Depth": "0"})
	if err != nil {
		return fmt.Errorf("连接 WebDAV 失败: %w", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return fmt.Errorf("WebDAV 认证失败 (HTTP %d)，请检查账号与应用密码", resp.StatusCode)
	}
	if resp.StatusCode != 200 && resp.StatusCode != 207 {
		return fmt.Errorf("WebDAV 返回异常状态 (HTTP %d)", resp.StatusCode)
	}
	return w.ensureDir()
}

func (w *webdavClient) upload(filename string, data []byte) error {
	if !isEncryptedName(filename) || !bytes.HasPrefix(data, []byte(backupcrypto.ArchiveHeader)) {
		return errors.New("拒绝上传非加密备份")
	}
	if err := w.ensureDir(); err != nil {
		return err
	}
	target := w.dirURL() + url.PathEscape(filename)
	resp, err := w.do(http.MethodPut, target, bytes.NewReader(data), map[string]string{
		"Content-Type":  "application/octet-stream",
		"If-None-Match": "*",
	})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("上传 WebDAV 失败 (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func (w *webdavClient) download(filename string) ([]byte, error) {
	target := w.dirURL() + url.PathEscape(filename)
	resp, err := w.do(http.MethodGet, target, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("下载远端备份失败 (HTTP %d)", resp.StatusCode)
	}
	return readWebDAVBounded(resp.Body, maxFullArchive+1024)
}

func (w *webdavClient) deleteFile(filename string) error {
	target := w.dirURL() + url.PathEscape(filename)
	resp, err := w.do(http.MethodDelete, target, nil, nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return nil
}

// Only our own timestamped archives are managed. Older plaintext copies are
// listed for explicit recovery but never considered deletion candidates.
var managedBackupName = regexp.MustCompile(`^ppeelink-backup-[0-9]{8}-[0-9]{6}([.][0-9]{9})?[.]tar[.]gz([.]enc)?$`)

func isEncryptedName(name string) bool {
	return managedBackupName.MatchString(name) && strings.HasSuffix(name, encryptedSuffix)
}

type davMultistatus struct {
	Responses []struct {
		Href     string `xml:"href"`
		Propstat []struct {
			Prop struct {
				ContentLength int64  `xml:"getcontentlength"`
				LastModified  string `xml:"getlastmodified"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

func (w *webdavClient) listBackups() ([]WebDAVRemoteFile, error) {
	resp, err := w.do("PROPFIND", w.dirURL(), nil, map[string]string{"Depth": "1"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return []WebDAVRemoteFile{}, nil
	}
	if resp.StatusCode != 200 && resp.StatusCode != 207 {
		return nil, fmt.Errorf("读取远端目录失败 (HTTP %d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, fmt.Errorf("解析 WebDAV 目录失败: %w", err)
	}
	files := make([]WebDAVRemoteFile, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		decoded, err := url.PathUnescape(r.Href)
		if err != nil {
			decoded = r.Href
		}
		name := path.Base(strings.TrimRight(decoded, "/"))
		if !managedBackupName.MatchString(name) {
			continue
		}
		item := WebDAVRemoteFile{Name: name}
		for _, ps := range r.Propstat {
			if ps.Prop.ContentLength > 0 {
				item.Size = ps.Prop.ContentLength
			}
			if ps.Prop.LastModified != "" {
				item.LastModified = ps.Prop.LastModified
			}
		}
		files = append(files, item)
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].Name > files[j].Name
	})
	return files, nil
}

func runWebDAVBackupWithConfig(cfg *models.WebDAVBackupSetting) (string, int, error) {
	if !webDAVBackupMu.TryLock() {
		return "", 0, errors.New("已有云备份正在进行，请稍后重试")
	}
	defer webDAVBackupMu.Unlock()
	key, err := backupcrypto.LoadKey()
	if err != nil {
		return "", 0, err
	}
	client, err := newWebDAVClient(cfg)
	if err != nil {
		return "", 0, err
	}
	archive, err := buildFullBackupArchiveBytes()
	if err != nil {
		return "", 0, err
	}
	archive, err = key.SealArchive(archive)
	if err != nil {
		return "", 0, err
	}
	filename := "ppeelink-backup-" + time.Now().UTC().Format("20060102-150405.000000000") + encryptedSuffix
	if err := client.upload(filename, archive); err != nil {
		now := time.Now()
		_ = models.DB.Model(cfg).Updates(map[string]any{
			"last_status":    "error",
			"last_error":     err.Error(),
			"last_backup_at": &now,
		}).Error
		return "", 0, err
	}

	// 自动按保留份数清理旧云端备份
	if cfg.KeepCount > 0 {
		if list, lerr := client.listBackups(); lerr == nil {
			seen := map[string]bool{}
			// Do not prune on an inconsistent listing or lose the just-written
			// file when remote names reflect a different clock.
			for _, f := range list {
				seen[f.Name] = true
			}
			if seen[filename] {
				kept := 1
				for _, f := range list {
					if !isEncryptedName(f.Name) || f.Name == filename || !seen[f.Name] {
						continue
					}
					delete(seen, f.Name)
					if kept < cfg.KeepCount {
						kept++
						continue
					}
					_ = client.deleteFile(f.Name)
				}
			}
		}
	}

	now := time.Now()
	_ = models.DB.Model(cfg).Updates(map[string]any{
		"last_status":    "ok",
		"last_error":     "",
		"last_file":      filename,
		"last_backup_at": &now,
	}).Error
	return filename, len(archive), nil
}

// RunScheduledWebDAVBackup 供 cron.go 每日定时调用，按配置周期自动备份到 WebDAV。
func RunScheduledWebDAVBackup() {
	if models.DB == nil {
		return
	}
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil || !cfg.Enabled || cfg.Schedule == "off" || strings.TrimSpace(cfg.URL) == "" {
		return
	}
	if cfg.LastBackupAt != nil && cfg.LastStatus == "ok" {
		elapsed := time.Since(*cfg.LastBackupAt)
		switch cfg.Schedule {
		case "daily":
			if elapsed < 22*time.Hour {
				return
			}
		case "every3d":
			if elapsed < 70*time.Hour {
				return
			}
		case "weekly":
			if elapsed < 166*time.Hour {
				return
			}
		default:
			return
		}
	}
	name, size, err := runWebDAVBackupWithConfig(cfg)
	if err != nil {
		log.Printf("[WebDAV] 自动云备份失败: %v", err)
		return
	}
	log.Printf("[WebDAV] 自动云备份完成: %s (%d bytes)", name, size)
}

// ---- HTTP Handlers ----

func WebDAVBackupGetConfig(c *gin.Context) {
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取 WebDAV 配置失败"})
		return
	}
	login, unlockErr := cfg.Login()
	_, keyErr := backupcrypto.LoadKey()
	keyMessage := ""
	if keyErr != nil {
		keyMessage = keyErr.Error()
	}
	if unlockErr != nil {
		keyMessage = unlockErr.Error()
	}
	displayURL := cfg.URL
	displayError := cfg.LastError
	if _, err := canonicalDAVURL(displayURL); err != nil {
		displayURL = ""
		displayError = ""
		keyMessage = "旧 WebDAV 地址含敏感信息或格式无效；请修订地址和凭据"
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"data": gin.H{
			"enabled":      cfg.Enabled,
			"preset":       cfg.Preset,
			"url":          displayURL,
			"username":     login.Username,
			"keyError":     keyMessage,
			"hasPassword":  login.Password != "" || (unlockErr != nil && (cfg.Password != "" || cfg.CredentialCipher != "")),
			"remoteDir":    cfg.RemoteDir,
			"schedule":     cfg.Schedule,
			"keepCount":    cfg.KeepCount,
			"lastStatus":   cfg.LastStatus,
			"lastError":    displayError,
			"lastFile":     cfg.LastFile,
			"lastBackupAt": cfg.LastBackupAt,
		},
	})
}

func WebDAVBackupSaveConfig(c *gin.Context) {
	var req struct {
		Enabled   bool   `json:"enabled"`
		Preset    string `json:"preset"`
		URL       string `json:"url"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		RemoteDir string `json:"remoteDir"`
		Schedule  string `json:"schedule"`
		KeepCount int    `json:"keepCount"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "参数无效"})
		return
	}
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取配置失败"})
		return
	}
	key, err := backupcrypto.LoadKey()
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	endpoint, err := canonicalDAVURL(req.URL)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	login, err := cfg.Login()
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	newUser := strings.TrimSpace(req.Username)
	oldEndpoint, _ := canonicalDAVURL(cfg.URL)
	if req.Password == "" && login.Password != "" && (endpoint != oldEndpoint || newUser != login.Username) {
		c.JSON(400, gin.H{"code": "40000", "msg": "修改 WebDAV 地址或账号时请重新输入应用密码"})
		return
	}
	login.Username = newUser
	if req.Password != "" {
		login.Password = req.Password
	}
	validate := *cfg
	validate.URL = endpoint
	validate.RemoteDir = req.RemoteDir
	if _, err := webDAVClientFor(&validate, login); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	protected, err := login.Encrypt(key)
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "无法保护 WebDAV 凭据"})
		return
	}
	if req.KeepCount <= 0 {
		req.KeepCount = 7
	}
	if req.KeepCount > 60 {
		req.KeepCount = 60
	}
	switch req.Schedule {
	case "off", "daily", "every3d", "weekly":
	default:
		req.Schedule = "daily"
	}
	if strings.TrimSpace(req.RemoteDir) == "" {
		req.RemoteDir = "ppeelink-backups"
	}
	updates := map[string]any{
		"enabled":           req.Enabled,
		"preset":            strings.TrimSpace(req.Preset),
		"url":               endpoint,
		"username":          "",
		"password":          "",
		"credential_cipher": protected,
		"remote_dir":        strings.Trim(strings.TrimSpace(req.RemoteDir), "/"),
		"schedule":          req.Schedule,
		"keep_count":        req.KeepCount,
	}
	if err := models.DB.Model(cfg).Updates(updates).Error; err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "保存失败"})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "msg": "WebDAV 备份配置已保存"})
}

func WebDAVBackupTest(c *gin.Context) {
	var req struct {
		URL       string `json:"url"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		RemoteDir string `json:"remoteDir"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "参数无效"})
		return
	}
	if _, err := backupcrypto.LoadKey(); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取配置失败"})
		return
	}
	login, err := cfg.Login()
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	testCfg := *cfg
	if req.URL != "" {
		testCfg.URL = req.URL
	}
	if req.RemoteDir != "" {
		testCfg.RemoteDir = req.RemoteDir
	}
	endpoint, _ := canonicalDAVURL(testCfg.URL)
	oldEndpoint, _ := canonicalDAVURL(cfg.URL)
	if req.Password == "" && login.Password != "" && (endpoint != oldEndpoint || (req.Username != "" && strings.TrimSpace(req.Username) != login.Username)) {
		c.JSON(400, gin.H{"code": "40000", "msg": "修改 WebDAV 地址或账号时请重新输入应用密码"})
		return
	}
	if req.Username != "" {
		login.Username = strings.TrimSpace(req.Username)
	}
	if req.Password != "" {
		login.Password = req.Password
	}
	client, err := webDAVClientFor(&testCfg, login)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	if err := client.testConnection(); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "msg": "WebDAV 连接正常，目录可写入"})
}

func WebDAVBackupRunNow(c *gin.Context) {
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取配置失败"})
		return
	}
	name, size, err := runWebDAVBackupWithConfig(cfg)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": "云备份失败: " + err.Error()})
		return
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"msg":  fmt.Sprintf("已上传云端快照 %s", name),
		"data": gin.H{"file": name, "bytes": size},
	})
}

func WebDAVBackupList(c *gin.Context) {
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取配置失败"})
		return
	}
	if strings.TrimSpace(cfg.URL) == "" {
		c.JSON(200, gin.H{"code": "00000", "data": []WebDAVRemoteFile{}})
		return
	}
	client, err := newWebDAVClient(cfg)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	files, err := client.listBackups()
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	c.JSON(200, gin.H{"code": "00000", "data": files})
}

func WebDAVBackupRestore(c *gin.Context) {
	var req struct {
		File                 string `json:"file"`
		AllowLegacyPlaintext bool   `json:"allowLegacyPlaintext"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.File) == "" {
		c.JSON(400, gin.H{"code": "40000", "msg": "请选择要恢复的云端备份文件"})
		return
	}
	filename := strings.TrimSpace(req.File)
	if !managedBackupName.MatchString(filename) {
		c.JSON(400, gin.H{"code": "40000", "msg": "文件名无效"})
		return
	}
	encrypted := isEncryptedName(filename)
	if !encrypted && !req.AllowLegacyPlaintext {
		c.JSON(400, gin.H{"code": "40000", "msg": "旧快照没有加密认证，只可在确认来源可信后显式恢复"})
		return
	}
	var key backupcrypto.Key
	if encrypted {
		var err error
		key, err = backupcrypto.LoadKey()
		if err != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
			return
		}
	}
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "读取配置失败"})
		return
	}
	client, err := newWebDAVClient(cfg)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	archive, err := client.download(filename)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	if encrypted {
		archive, err = key.OpenArchive(archive)
		if err != nil {
			c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
			return
		}
	}
	tplCount, err := restoreFullBackupFromArchive(archive)
	if err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}
	c.JSON(200, gin.H{
		"code": "00000",
		"msg":  fmt.Sprintf("已从云端恢复 %s（恢复 %d 个模板）", filename, tplCount),
		"data": gin.H{"file": filename, "templates": tplCount},
	})
}
