package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"ppeelink/internal/backupcrypto"
	"ppeelink/models"
)

func syntheticBackupKey(t *testing.T, ch byte) (string, string) {
	t.Helper()
	value := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{ch}, 32))
	filename := filepath.Join(t.TempDir(), "fixture.key")
	if err := os.WriteFile(filename, []byte(value+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return filename, value
}

func backupTestFS(t *testing.T) {
	t.Helper()
	setupTestDB(t)
	pool, err := models.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	t.Chdir(t.TempDir())
	old := baseTemplateDir
	baseTemplateDir = filepath.Join(mustTestWD(t), "template")
	t.Cleanup(func() { baseTemplateDir = old })
	if err := os.Mkdir(baseTemplateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := models.DB.AutoMigrate(&models.WebDAVBackupSetting{}, &models.PanelSession{}); err != nil {
		t.Fatal(err)
	}
}

func mustTestWD(t *testing.T) string {
	t.Helper()
	s, e := os.Getwd()
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestWebDAVBackupClientAndRetention(t *testing.T) {
	backupTestFS(t)
	key, rawKey := syntheticBackupKey(t, 'A')
	t.Setenv(backupcrypto.KeyFileEnv, key)
	const username = "reader@example.invalid"
	const password = "synthetic-application-password"
	const legacy = "ppeelink-backup-20260101-000000.tar.gz"
	const stale = "ppeelink-backup-20260101-000001.tar.gz.enc"
	const recent = "ppeelink-backup-20260102-000001.tar.gz.enc"
	var mu sync.Mutex
	store := map[string][]byte{legacy: []byte("legacy"), stale: []byte("stale"), recent: []byte("recent"), "unrelated.tar.gz": []byte("other")}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		user, pass, ok := r.BasicAuth()
		if !ok || user != username || pass != password {
			w.WriteHeader(401)
			return
		}
		name := path.Base(r.URL.Path)
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(201)
		case "PUT":
			body, e := io.ReadAll(r.Body)
			if e != nil || r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("If-None-Match") != "*" || !bytes.HasPrefix(body, []byte(backupcrypto.ArchiveHeader)) {
				w.WriteHeader(400)
				return
			}
			store[name] = body
			w.WriteHeader(201)
		case "GET":
			data, exists := store[name]
			if !exists {
				w.WriteHeader(404)
				return
			}
			w.Write(data)
		case "DELETE":
			delete(store, name)
			w.WriteHeader(204)
		case "PROPFIND":
			w.WriteHeader(207)
			fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:">`)
			for file, data := range store {
				fmt.Fprintf(w, `<d:response><d:href>/dav/ppeelink-backups/%s</d:href><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop></d:propstat></d:response>`, file, len(data))
			}
			fmt.Fprint(w, `</d:multistatus>`)
		default:
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()
	r := gin.New()
	g := r.Group("/api/v1/ops/backup")
	g.PUT("/webdav/config", WebDAVBackupSaveConfig)
	g.GET("/webdav/config", WebDAVBackupGetConfig)
	g.POST("/webdav/test", WebDAVBackupTest)
	g.POST("/webdav/run", WebDAVBackupRunNow)
	g.GET("/webdav/list", WebDAVBackupList)
	g.POST("/webdav/restore", WebDAVBackupRestore)
	g.GET("/full", ConfigBackupFull)
	g.POST("/full/restore", ConfigBackupFullRestore)
	jsonCall := func(method, url string, data any, want int) []byte {
		t.Helper()
		body, e := json.Marshal(data)
		if e != nil {
			t.Fatal(e)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/v1/ops/backup/"+url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s status %d want %d: %s", method, url, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	readMarker := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(baseTemplateDir, "marker.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	writeMarker := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(baseTemplateDir, "marker.txt"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfgData := map[string]any{"url": srv.URL + "/dav", "username": username, "password": password, "remoteDir": "ppeelink-backups", "keepCount": 2}
	jsonCall("PUT", "webdav/config", cfgData, 200)
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Username != "" || cfg.Password != "" || cfg.CredentialCipher == "" {
		t.Fatal("login stored unprotected")
	}
	gotConfig := jsonCall("GET", "webdav/config", nil, 200)
	if !bytes.Contains(gotConfig, []byte(username)) || bytes.Contains(gotConfig, []byte(password)) || bytes.Contains(gotConfig, []byte(cfg.CredentialCipher)) {
		t.Fatal("public config leaked a secret or lost the display account")
	}
	delete(cfgData, "password")
	jsonCall("PUT", "webdav/config", cfgData, 200)
	jsonCall("POST", "webdav/test", cfgData, 200)
	requests := func() int { mu.Lock(); defer mu.Unlock(); return calls }
	before := requests()
	jsonCall("POST", "webdav/test", map[string]any{"url": srv.URL + "/other"}, 400)
	if requests() != before {
		t.Fatal("saved password sent to changed endpoint")
	}
	writeMarker("archived fixture")
	sess := models.PanelSession{Digest: "synthetic-active-session", UserID: 1, AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
	if err := models.DB.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	result := jsonCall("POST", "webdav/run", nil, 200)
	var reply struct {
		Data struct {
			File  string
			Bytes int
		}
	}
	if err := json.Unmarshal(result, &reply); err != nil {
		t.Fatal(err)
	}
	name := reply.Data.File
	mu.Lock()
	encrypted := bytes.Clone(store[name])
	_, old := store[stale]
	_, retained := store[recent]
	_, preserved := store[legacy]
	_, other := store["unrelated.tar.gz"]
	mu.Unlock()
	if !isEncryptedName(name) || len(encrypted) != reply.Data.Bytes || old || !retained || !preserved || !other {
		t.Fatal("archive type, size or retention incorrect")
	}
	if listing := string(jsonCall("GET", "webdav/list", nil, 200)); !strings.Contains(listing, name) || !strings.Contains(listing, legacy) || strings.Contains(listing, "unrelated") {
		t.Fatal("wrong backup list")
	}
	local := jsonCall("GET", "full", nil, 200) // local .tar.gz remains explicitly unencrypted
	dbPayload := func(body []byte) []byte {
		t.Helper()
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, e := tr.Next()
			if e != nil {
				t.Fatal("archive missing DB")
			}
			if h.Name == "db/ppeelink.db" {
				v, e := io.ReadAll(tr)
				if e != nil {
					t.Fatal(e)
				}
				return v
			}
		}
	}
	dbBytes := dbPayload(local)
	for _, s := range []string{username, password, rawKey, sess.Digest} {
		if bytes.Contains(dbBytes, []byte(s)) {
			t.Fatal("local archive contains raw credentials, key, or live session")
		}
	}
	mu.Lock()
	store[legacy] = local
	mu.Unlock()
	writeMarker("current fixture")
	restore := func(name string, legacy bool, want int) {
		jsonCall("POST", "webdav/restore", map[string]any{"file": name, "allowLegacyPlaintext": legacy}, want)
	}
	t.Setenv(backupcrypto.KeyFileEnv, "")
	before = requests()
	jsonCall("POST", "webdav/run", nil, 400)
	restore(name, false, 400)
	jsonCall("PUT", "webdav/config", cfgData, 400)
	if requests() != before || readMarker() != "current fixture" {
		t.Fatal("missing-key operation touched remote or restore target")
	}
	t.Setenv(backupcrypto.KeyFileEnv, key)
	wrong, _ := syntheticBackupKey(t, 'B')
	t.Setenv(backupcrypto.KeyFileEnv, wrong)
	restore(name, false, 400)
	t.Setenv(backupcrypto.KeyFileEnv, key)
	tampered := bytes.Clone(encrypted)
	tampered[len(tampered)-1] ^= 1
	mu.Lock()
	store[name] = tampered
	mu.Unlock()
	restore(name, false, 400)
	mu.Lock()
	store[name] = local
	mu.Unlock()
	restore(name, true, 400) // encrypted name must never downgrade even when legacy=true
	mu.Lock()
	store[name] = encrypted
	mu.Unlock()
	restore(legacy, false, 400)
	if readMarker() != "current fixture" {
		t.Fatal("rejected restore modified templates")
	}
	restore(name, false, 200)
	defer models.CloseSqlite()
	if readMarker() != "archived fixture" {
		t.Fatal("cloud restore lost template")
	}
	var n int64
	if err := models.DB.Model(&models.PanelSession{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal("restore resurrected a session")
	}
	writeMarker("current again")
	restore(legacy, true, 200)
	if readMarker() != "archived fixture" {
		t.Fatal("explicit trusted legacy restore failed")
	}
	upload := func(filename string, data []byte, want int) {
		t.Helper()
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		f, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(data)
		w.Close()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/ops/backup/full/restore", &b)
		req.Header.Set("Content-Type", w.FormDataContentType())
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("local restore %d want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	writeMarker("unchanged")
	upload(name, local, 400)
	upload(name, tampered, 400)
	t.Setenv(backupcrypto.KeyFileEnv, wrong)
	upload(name, encrypted, 400)
	t.Setenv(backupcrypto.KeyFileEnv, key)
	if readMarker() != "unchanged" {
		t.Fatal("local rejection mutated templates")
	}
	upload(name, encrypted, 200)
	if readMarker() != "archived fixture" {
		t.Fatal("local encrypted restore failed")
	}
}

func TestWebDAVLegacyMigrationAllOrNothing(t *testing.T) {
	backupTestFS(t)
	const user = "synthetic-legacy-user"
	const pass = "synthetic-legacy-pw"
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		t.Fatal(err)
	}
	if err := models.DB.Model(cfg).Updates(map[string]any{"username": user, "password": pass}).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv(backupcrypto.KeyFileEnv, "")
	if err := models.MigrateLegacyWebDAVCredentials(models.DB); err == nil {
		t.Fatal("missing key accepted")
	}
	cfg, err = models.GetOrCreateWebDAVBackupSetting()
	if err != nil || cfg.Username != user || cfg.Password != pass || cfg.CredentialCipher != "" {
		t.Fatal("lost original")
	}
	if _, err = cfg.Login(); err == nil {
		t.Fatal("used plaintext legacy login")
	}
	if _, err = buildFullBackupArchiveBytes(); err == nil {
		t.Fatal("exported unprotected legacy credentials")
	}
	key, _ := syntheticBackupKey(t, 'C')
	t.Setenv(backupcrypto.KeyFileEnv, key)
	if err := models.MigrateLegacyWebDAVCredentials(models.DB); err != nil {
		t.Fatal(err)
	}
	cfg, err = models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		t.Fatal(err)
	}
	v, err := cfg.Login()
	if err != nil || cfg.Username != "" || cfg.Password != "" || v.Username != user || v.Password != pass {
		t.Fatal("failed to migrate")
	}
	first := cfg.CredentialCipher
	if err := models.MigrateLegacyWebDAVCredentials(models.DB); err != nil {
		t.Fatal(err)
	}
	wrong, _ := syntheticBackupKey(t, 'D')
	t.Setenv(backupcrypto.KeyFileEnv, wrong)
	if err := models.MigrateLegacyWebDAVCredentials(models.DB); err == nil {
		t.Fatal("wrong existing key accepted")
	}
	cfg, err = models.GetOrCreateWebDAVBackupSetting()
	if err != nil || cfg.CredentialCipher != first {
		t.Fatal("overwrote encrypted credential")
	}
}

// Use a DB genuinely predating the encrypted credential column and the
// session table, not just a modern archive renamed to the old extension.
func TestWebDAVRestoreHistoricalSchema(t *testing.T) {
	backupTestFS(t)
	file := filepath.Join(t.TempDir(), "historical.db")
	hist, err := gorm.Open(sqlite.Open(file), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rawDB, err := hist.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := hist.AutoMigrate(&models.User{}); err != nil {
		t.Fatal(err)
	}
	if err := hist.Exec("CREATE TABLE webdav_backup_settings (id integer primary key, username text, password text, url text)").Error; err != nil {
		t.Fatal(err)
	}
	if err := hist.Exec("INSERT INTO webdav_backup_settings VALUES (1, ?, ?, ?)", "synthetic-historic", "legacy-fixture-password", "https://dav.example.invalid/").Error; err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, v := range map[string][]byte{"db/ppeelink.db": data, "template/mark.txt": []byte("historic template")} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(v)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	call := func(want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/api/v1/ops/backup/full/restore", bytes.NewReader(b.Bytes()))
		ConfigBackupFullRestore(c)
		if rec.Code != want {
			t.Fatalf("historical restore %d want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	t.Setenv(backupcrypto.KeyFileEnv, "")
	old := models.DB
	call(400)
	if old != models.DB {
		t.Fatal("missing migration key replaced live DB")
	}
	if _, err := os.Stat(filepath.Join(baseTemplateDir, "mark.txt")); !os.IsNotExist(err) {
		t.Fatal("missing migration key touched templates")
	}
	key, _ := syntheticBackupKey(t, 'E')
	t.Setenv(backupcrypto.KeyFileEnv, key)
	call(200)
	defer models.CloseSqlite()
	cfg, err := models.GetOrCreateWebDAVBackupSetting()
	if err != nil {
		t.Fatal(err)
	}
	login, err := cfg.Login()
	if err != nil || login.Username != "synthetic-historic" || login.Password != "legacy-fixture-password" || cfg.Username != "" || cfg.Password != "" || cfg.CredentialCipher == "" {
		t.Fatal("historic login not migrated into protected storage")
	}
}
