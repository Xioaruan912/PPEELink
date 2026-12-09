package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"ppeelink/agentversion"
)

const (
	defaultAgentGitHubRepo   = "Xioaruan912/PPEELink"
	agentReleaseTagPrefix    = "agent-v"
	agentReleaseRemoteTTL    = 60 * time.Second
	maxAgentBinarySyncBytes  = 64 * 1024 * 1024
)

var (
	agentReleaseGitHubAPIBase = "https://api.github.com"

	agentReleaseSyncMu sync.Mutex

	agentReleaseRemoteCacheMu sync.Mutex
	agentReleaseRemoteCache   struct {
		repo      string
		fetchedAt time.Time
		info      *remoteAgentReleaseInfo
	}
)

type githubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type githubReleaseRecord struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	HTMLURL     string               `json:"html_url"`
	Draft       bool                 `json:"draft"`
	Prerelease  bool                 `json:"prerelease"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

type remoteAgentReleaseInfo struct {
	Repo        string               `json:"repo"`
	Tag         string               `json:"tag"`
	Version     string               `json:"version"`
	ReleaseURL  string               `json:"releaseUrl"`
	PublishedAt string               `json:"publishedAt"`
	Assets      []githubReleaseAsset `json:"-"`
}

func agentGitHubRepo() string {
	repo := strings.TrimSpace(os.Getenv("PPEELINK_AGENT_GITHUB_REPO"))
	if repo == "" {
		return defaultAgentGitHubRepo
	}
	return strings.Trim(repo, "/")
}

func newGitHubSyncHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          8,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       15 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: timeout,
		},
	}
}

func applyGitHubHeaders(req *http.Request, accept string) {
	req.Header.Set("User-Agent", "PPEELink-Panel-AgentSync")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if tok := strings.TrimSpace(os.Getenv("PPEELINK_GITHUB_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
}

func fetchLatestRemoteAgentRelease(ctx context.Context, forceRefresh bool) (*remoteAgentReleaseInfo, error) {
	repo := agentGitHubRepo()
	if !forceRefresh {
		agentReleaseRemoteCacheMu.Lock()
		if agentReleaseRemoteCache.repo == repo &&
			agentReleaseRemoteCache.info != nil &&
			time.Since(agentReleaseRemoteCache.fetchedAt) < agentReleaseRemoteTTL {
			cached := *agentReleaseRemoteCache.info
			agentReleaseRemoteCacheMu.Unlock()
			return &cached, nil
		}
		agentReleaseRemoteCacheMu.Unlock()
	}

	client := newGitHubSyncHTTPClient(12 * time.Second)
	defer client.CloseIdleConnections()

	endpoint := fmt.Sprintf("%s/repos/%s/releases?per_page=20", strings.TrimRight(agentReleaseGitHubAPIBase, "/"), repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	applyGitHubHeaders(req, "application/vnd.github+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 GitHub Releases 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GitHub Releases 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var releases []githubReleaseRecord
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&releases); err != nil {
		return nil, fmt.Errorf("解析 GitHub Releases 失败: %w", err)
	}

	var best *remoteAgentReleaseInfo
	for _, rel := range releases {
		if rel.Draft {
			continue
		}
		if !strings.HasPrefix(rel.TagName, agentReleaseTagPrefix) {
			continue
		}
		ver := strings.TrimPrefix(rel.TagName, agentReleaseTagPrefix)
		if _, _, ok := agentversion.Parse(ver); !ok {
			continue
		}
		hasManifest := false
		for _, a := range rel.Assets {
			if a.Name == "release.json" && a.BrowserDownloadURL != "" {
				hasManifest = true
				break
			}
		}
		if !hasManifest {
			continue
		}
		if best == nil {
			best = &remoteAgentReleaseInfo{
				Repo:        repo,
				Tag:         rel.TagName,
				Version:     ver,
				ReleaseURL:  rel.HTMLURL,
				PublishedAt: rel.PublishedAt,
				Assets:      rel.Assets,
			}
			continue
		}
		if cmp, ok := agentversion.Compare(ver, best.Version); ok && cmp > 0 {
			best = &remoteAgentReleaseInfo{
				Repo:        repo,
				Tag:         rel.TagName,
				Version:     ver,
				ReleaseURL:  rel.HTMLURL,
				PublishedAt: rel.PublishedAt,
				Assets:      rel.Assets,
			}
		}
	}

	if best == nil {
		return nil, fmt.Errorf("GitHub 仓库 %s 暂未找到带 release.json 的 Server Agent 发行版（标签格式 agent-vX.Y）", repo)
	}

	agentReleaseRemoteCacheMu.Lock()
	agentReleaseRemoteCache.repo = repo
	agentReleaseRemoteCache.fetchedAt = time.Now()
	copyInfo := *best
	agentReleaseRemoteCache.info = &copyInfo
	agentReleaseRemoteCacheMu.Unlock()

	return best, nil
}

func findReleaseAssetURL(assets []githubReleaseAsset, name string) string {
	for _, a := range assets {
		if a.Name == name && strings.TrimSpace(a.BrowserDownloadURL) != "" {
			return strings.TrimSpace(a.BrowserDownloadURL)
		}
	}
	return ""
}

func downloadGitHubBytes(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	applyGitHubHeaders(req, "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败 (HTTP %d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件超出允许大小限制")
	}
	return data, nil
}

func downloadAndVerifyGitHubFile(ctx context.Context, client *http.Client, rawURL, dstPath, expectedSHA256 string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	applyGitHubHeaders(req, "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载失败 (HTTP %d)", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxAgentBinarySyncBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return closeErr
	}
	if n > maxAgentBinarySyncBytes {
		_ = os.Remove(dstPath)
		return fmt.Errorf("二进制超出大小限制")
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, strings.TrimSpace(expectedSHA256)) {
		_ = os.Remove(dstPath)
		return fmt.Errorf("SHA256 校验失败: 期望 %s，实际 %s", expectedSHA256, actual)
	}
	return nil
}

func verifyManifestSigBytes(rawManifest, sigBytes []byte) error {
	keyFile := os.Getenv("PPEELINK_AGENT_PUBLIC_KEY_FILE")
	if keyFile == "" {
		return nil
	}
	// Stage temporary dir check? Simpler: write sig into temp check using verifyAgentReleaseSignature logic.
	tmpDir, err := os.MkdirTemp("", "agent-sig-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if len(sigBytes) > 0 {
		if err := os.WriteFile(filepath.Join(tmpDir, "release.json.sig"), sigBytes, 0o600); err != nil {
			return err
		}
	}
	prevDir := os.Getenv("PPEELINK_AGENT_RELEASE_DIR")
	_ = os.Setenv("PPEELINK_AGENT_RELEASE_DIR", tmpDir)
	err = verifyAgentReleaseSignature(rawManifest, true)
	if prevDir == "" {
		_ = os.Unsetenv("PPEELINK_AGENT_RELEASE_DIR")
	} else {
		_ = os.Setenv("PPEELINK_AGENT_RELEASE_DIR", prevDir)
	}
	return err
}

// AgentReleaseRemoteStatus 检查 GitHub Releases 上的最新 Server Agent 版本并与本地对比。
func AgentReleaseRemoteStatus(c *gin.Context) {
	localVersion := currentAgentReleaseVersion()
	force := c.Query("refresh") == "1" || strings.EqualFold(c.Query("refresh"), "true")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 14*time.Second)
	defer cancel()

	remote, err := fetchLatestRemoteAgentRelease(ctx, force)
	if err != nil {
		c.JSON(200, gin.H{
			"code": "00000",
			"data": gin.H{
				"repo":              agentGitHubRepo(),
				"localVersion":      localVersion,
				"remoteVersion":     "",
				"hasUpdate":         false,
				"signatureRequired": os.Getenv("PPEELINK_AGENT_PUBLIC_KEY_FILE") != "",
				"error":             err.Error(),
			},
			"msg": "检查远程版本失败",
		})
		return
	}

	hasUpdate := false
	if localVersion == "" {
		hasUpdate = true
	} else if cmp, ok := agentversion.Compare(localVersion, remote.Version); ok && cmp < 0 {
		hasUpdate = true
	}

	c.JSON(200, gin.H{
		"code": "00000",
		"data": gin.H{
			"repo":              remote.Repo,
			"localVersion":      localVersion,
			"remoteVersion":     remote.Version,
			"remoteTag":         remote.Tag,
			"releaseUrl":        remote.ReleaseURL,
			"publishedAt":       remote.PublishedAt,
			"hasUpdate":         hasUpdate,
			"signatureRequired": os.Getenv("PPEELINK_AGENT_PUBLIC_KEY_FILE") != "",
		},
		"msg": "ok",
	})
}

// AgentReleaseSyncFromGitHub 从 GitHub Releases 拉取最新 Server Agent 三架构产物，
// 全量校验 SHA256（及可选 Ed25519 签名）后原子落盘至本地 downloads/agent/ 目录。
func AgentReleaseSyncFromGitHub(c *gin.Context) {
	if !agentReleaseSyncMu.TryLock() {
		c.JSON(409, gin.H{"code": "40900", "msg": "已有同步任务正在进行，请稍候"})
		return
	}
	defer agentReleaseSyncMu.Unlock()

	previousVersion := currentAgentReleaseVersion()

	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()

	remote, err := fetchLatestRemoteAgentRelease(ctx, true)
	if err != nil {
		c.JSON(502, gin.H{"code": "50200", "msg": err.Error()})
		return
	}

	manifestURL := findReleaseAssetURL(remote.Assets, "release.json")
	if manifestURL == "" {
		c.JSON(502, gin.H{"code": "50200", "msg": "远程发行版缺少 release.json"})
		return
	}

	client := newGitHubSyncHTTPClient(45 * time.Second)
	defer client.CloseIdleConnections()

	rawManifest, err := downloadGitHubBytes(ctx, client, manifestURL, 64*1024)
	if err != nil {
		c.JSON(502, gin.H{"code": "50200", "msg": "下载 release.json 失败: " + err.Error()})
		return
	}

	var sigBytes []byte
	if sigURL := findReleaseAssetURL(remote.Assets, "release.json.sig"); sigURL != "" {
		sigBytes, err = downloadGitHubBytes(ctx, client, sigURL, 1024)
		if err != nil {
			c.JSON(502, gin.H{"code": "50200", "msg": "下载 release.json.sig 失败: " + err.Error()})
			return
		}
	}

	if err := verifyManifestSigBytes(rawManifest, sigBytes); err != nil {
		c.JSON(400, gin.H{"code": "40000", "msg": err.Error()})
		return
	}

	var manifest agentReleaseManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		c.JSON(502, gin.H{"code": "50200", "msg": "远程 release.json 格式无效"})
		return
	}
	if _, _, ok := agentversion.Parse(manifest.Version); !ok {
		c.JSON(502, gin.H{"code": "50200", "msg": "远程 release.json 版本号格式无效"})
		return
	}
	if len(manifest.Artifacts) == 0 {
		c.JSON(502, gin.H{"code": "50200", "msg": "远程 release.json 未包含任何架构产物"})
		return
	}

	releaseDir := agentReleaseDirectory()
	if err := os.MkdirAll(releaseDir, 0o755); err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "创建发行目录失败: " + err.Error()})
		return
	}

	type stagedArtifact struct {
		tmpPath   string
		finalPath string
		fileName  string
	}
	staged := make([]stagedArtifact, 0, len(manifest.Artifacts))
	cleanupStaged := func() {
		for _, s := range staged {
			_ = os.Remove(s.tmpPath)
		}
	}

	archKeys := make([]string, 0, len(manifest.Artifacts))
	for k := range manifest.Artifacts {
		archKeys = append(archKeys, k)
	}
	sort.Strings(archKeys)

	for _, archKey := range archKeys {
		entry := manifest.Artifacts[archKey]
		cleanName := filepath.Base(strings.TrimSpace(entry.File))
		if cleanName == "" || cleanName == "." || cleanName == ".." || cleanName != entry.File || strings.ContainsAny(cleanName, `/\`) {
			cleanupStaged()
			c.JSON(502, gin.H{"code": "50200", "msg": "远程发行清单包含非法文件名: " + entry.File})
			return
		}
		if len(strings.TrimSpace(entry.SHA256)) != 64 {
			cleanupStaged()
			c.JSON(502, gin.H{"code": "50200", "msg": "远程发行清单缺少有效 SHA256: " + cleanName})
			return
		}
		assetURL := findReleaseAssetURL(remote.Assets, cleanName)
		if assetURL == "" {
			cleanupStaged()
			c.JSON(502, gin.H{"code": "50200", "msg": "GitHub Release 缺少产物文件: " + cleanName})
			return
		}

		tmpPath := filepath.Join(releaseDir, cleanName+".sync.tmp")
		finalPath := filepath.Join(releaseDir, cleanName)
		if err := downloadAndVerifyGitHubFile(ctx, client, assetURL, tmpPath, entry.SHA256); err != nil {
			cleanupStaged()
			c.JSON(502, gin.H{"code": "50200", "msg": fmt.Sprintf("拉取 %s 失败: %v", cleanName, err)})
			return
		}
		staged = append(staged, stagedArtifact{tmpPath: tmpPath, finalPath: finalPath, fileName: cleanName})
	}

	// Atomically promote binaries first, then signature (if present), then release.json last.
	syncedFiles := make([]string, 0, len(staged))
	for _, s := range staged {
		if err := os.Rename(s.tmpPath, s.finalPath); err != nil {
			cleanupStaged()
			c.JSON(500, gin.H{"code": "50000", "msg": fmt.Sprintf("写入 %s 失败: %v", s.fileName, err)})
			return
		}
		syncedFiles = append(syncedFiles, s.fileName)
	}

	if len(sigBytes) > 0 {
		sigTmp := filepath.Join(releaseDir, "release.json.sig.sync.tmp")
		if err := os.WriteFile(sigTmp, sigBytes, 0o644); err != nil {
			c.JSON(500, gin.H{"code": "50000", "msg": "写入签名文件失败: " + err.Error()})
			return
		}
		if err := os.Rename(sigTmp, filepath.Join(releaseDir, "release.json.sig")); err != nil {
			_ = os.Remove(sigTmp)
			c.JSON(500, gin.H{"code": "50000", "msg": "切换签名文件失败: " + err.Error()})
			return
		}
	}

	manifestTmp := filepath.Join(releaseDir, "release.json.sync.tmp")
	if err := os.WriteFile(manifestTmp, rawManifest, 0o644); err != nil {
		c.JSON(500, gin.H{"code": "50000", "msg": "写入 release.json 失败: " + err.Error()})
		return
	}
	if err := os.Rename(manifestTmp, filepath.Join(releaseDir, "release.json")); err != nil {
		_ = os.Remove(manifestTmp)
		c.JSON(500, gin.H{"code": "50000", "msg": "切换 release.json 失败: " + err.Error()})
		return
	}

	// Clear cached digests so subsequent downloads immediately read the new files.
	artifactDigestCache.Lock()
	artifactDigestCache.byArch = make(map[string]cachedArtifactDigest)
	artifactDigestCache.Unlock()

	c.JSON(200, gin.H{
		"code": "00000",
		"data": gin.H{
			"version":         manifest.Version,
			"previousVersion": previousVersion,
			"tag":             remote.Tag,
			"syncedFiles":     syncedFiles,
			"syncedAt":        time.Now().UTC().Format(time.RFC3339),
		},
		"msg": fmt.Sprintf("已从 GitHub 同步 Server Agent v%s 并通过 SHA256 校验", manifest.Version),
	})
}
