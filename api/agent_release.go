package api

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"ppeelink/agentversion"
)

type agentReleaseEntry struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}
type agentReleaseManifest struct {
	Version   string                       `json:"version"`
	Artifacts map[string]agentReleaseEntry `json:"artifacts"`
}
type agentArtifact struct{ Path, Version, SHA256 string }

func agentReleaseDirectory() string {
	if dir := os.Getenv("PPEELINK_AGENT_RELEASE_DIR"); dir != "" {
		return dir
	}
	return filepath.Join("downloads", "agent")
}
func readAgentRelease() (agentReleaseManifest, error) {
	return readAgentReleaseWithTrust(false)
}

func readAgentReleaseWithTrust(requireSignature bool) (agentReleaseManifest, error) {
	var m agentReleaseManifest
	f, e := os.Open(filepath.Join(agentReleaseDirectory(), "release.json"))
	if e != nil {
		return m, fmt.Errorf("尚未发布独立 Agent 程序，请部署 agent 分支的构建产物")
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if e != nil {
		return m, e
	}
	if len(raw) > 64*1024 {
		return m, fmt.Errorf("Agent 发行清单超过大小限制")
	}
	if e = verifyAgentReleaseSignature(raw, requireSignature); e != nil {
		return m, e
	}
	if e = json.Unmarshal(raw, &m); e != nil {
		return m, fmt.Errorf("Agent 发行清单无效")
	}
	if _, _, ok := agentversion.Parse(m.Version); !ok {
		return m, fmt.Errorf("Agent 发行版本格式无效")
	}
	return m, nil
}
func readSmallAgentFile(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("Agent 信任文件过大")
	}
	return b, nil
}

func verifyAgentReleaseSignature(raw []byte, required bool) error {
	keyFile := os.Getenv("PPEELINK_AGENT_PUBLIC_KEY_FILE")
	if keyFile == "" {
		if required {
			return fmt.Errorf("首装前请配置独立的 Agent 发布公钥")
		}
		return nil
	}
	keyPEM, err := readSmallAgentFile(keyFile, 4096)
	if err != nil {
		return fmt.Errorf("Agent 发布公钥不可读")
	}
	block, rest := pem.Decode(keyPEM)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(rest)) != "" {
		return fmt.Errorf("Agent 发布公钥必须是单个 Ed25519 PEM 公钥")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	pub, ok := key.(ed25519.PublicKey)
	if err != nil || !ok {
		return fmt.Errorf("Agent 发布公钥必须使用 Ed25519")
	}
	sig, err := readSmallAgentFile(filepath.Join(agentReleaseDirectory(), "release.json.sig"), ed25519.SignatureSize)
	if err != nil || !ed25519.Verify(pub, raw, sig) {
		return fmt.Errorf("Agent 发行清单缺少有效发布签名")
	}
	return nil
}

func currentAgentReleaseVersion() string {
	m, e := readAgentRelease()
	if e != nil {
		return ""
	}
	return m.Version
}

type cachedArtifactDigest struct {
	path, digest string
	info         os.FileInfo
}

var artifactDigestCache = struct {
	sync.Mutex
	byArch map[string]cachedArtifactDigest
}{byArch: make(map[string]cachedArtifactDigest)}

func describedAgentArtifact(arch string) (agentArtifact, os.FileInfo, error) {
	if arch == "" {
		arch = runtime.GOARCH
	}
	switch arch {
	case "amd64", "arm64", "arm":
	default:
		return agentArtifact{}, nil, fmt.Errorf("未发布此架构的 Agent：%s", arch)
	}
	m, err := readAgentRelease()
	if err != nil {
		return agentArtifact{}, nil, err
	}
	entry, ok := m.Artifacts["linux/"+arch]
	if !ok {
		return agentArtifact{}, nil, fmt.Errorf("尚未发布 Linux %s Agent", arch)
	}
	if entry.File == "" || filepath.Base(entry.File) != entry.File || strings.ContainsAny(entry.File, "\\\x00") {
		return agentArtifact{}, nil, fmt.Errorf("Agent 发行文件名无效")
	}
	expected, err := hex.DecodeString(entry.SHA256)
	if err != nil || len(expected) != sha256.Size {
		return agentArtifact{}, nil, fmt.Errorf("Agent 发行校验值无效")
	}
	path := filepath.Join(agentReleaseDirectory(), entry.File)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 128<<20 {
		return agentArtifact{}, nil, fmt.Errorf("Agent 发行文件缺失或无效")
	}
	return agentArtifact{Path: path, Version: m.Version, SHA256: strings.ToLower(entry.SHA256)}, info, nil
}

func sameArtifactFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func verifiedAgentFile(a agentArtifact, info os.FileInfo) (*os.File, error) {
	f, err := os.Open(a.Path)
	if err != nil {
		return nil, err
	}
	closeBad := func(message string) (*os.File, error) {
		f.Close()
		return nil, fmt.Errorf("%s", message)
	}
	opened, err := f.Stat()
	if err != nil || !sameArtifactFile(info, opened) {
		return closeBad("Agent 发行文件在校验前已变化")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, (128<<20)+1))
	after, statErr := f.Stat()
	if err != nil || n != info.Size() || statErr != nil || !sameArtifactFile(opened, after) {
		return closeBad("Agent 发行文件读取失败或在校验期间已变化")
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return closeBad("Agent 发行文件 SHA256 不匹配")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return closeBad("Agent 发行文件不能重读")
	}
	return f, nil
}

func loadAgentArtifact(arch string) (agentArtifact, error) {
	a, info, err := describedAgentArtifact(arch)
	if err != nil {
		return agentArtifact{}, err
	}
	f, err := verifiedAgentFile(a, info)
	if err != nil {
		return agentArtifact{}, err
	}
	f.Close()
	return a, nil
}

func agentArtifactHash(arch string) string {
	if arch == "" {
		arch = runtime.GOARCH
	}
	a, info, err := describedAgentArtifact(arch)
	if err != nil {
		return ""
	}
	artifactDigestCache.Lock()
	defer artifactDigestCache.Unlock()
	old := artifactDigestCache.byArch[arch]
	if old.info != nil && old.path == a.Path && old.digest == a.SHA256 && sameArtifactFile(old.info, info) {
		return a.SHA256
	}
	f, err := verifiedAgentFile(a, info)
	if err != nil {
		delete(artifactDigestCache.byArch, arch)
		return ""
	}
	f.Close()
	artifactDigestCache.byArch[arch] = cachedArtifactDigest{a.Path, a.SHA256, info}
	return a.SHA256
}

func serveAgentArtifact(c *gin.Context, filename string) {
	a, info, err := describedAgentArtifact(c.Query("arch"))
	if err != nil {
		c.JSON(503, gin.H{"code": "50300", "msg": err.Error()})
		return
	}
	f, err := verifiedAgentFile(a, info)
	if err != nil {
		c.JSON(503, gin.H{"code": "50300", "msg": "Agent 发行文件未通过校验"})
		return
	}
	defer f.Close()
	c.Header("Content-Disposition", "attachment; filename="+filename)
	c.Header("Cache-Control", "no-store")
	c.Header("X-Agent-Version", a.Version)
	c.Header("X-Agent-SHA256", a.SHA256)
	http.ServeContent(c.Writer, c.Request, filename, info.ModTime(), f)
}
