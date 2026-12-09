package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestAgentReleaseRemoteCheckAndSync(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	t.Setenv("PPEELINK_AGENT_RELEASE_DIR", tmpDir)
	t.Setenv("PPEELINK_AGENT_PUBLIC_KEY_FILE", "")
	t.Setenv("PPEELINK_AGENT_GITHUB_REPO", "example/PPEELink")

	// Seed local release.json at 1.26
	oldManifest := `{"version":"1.26","artifacts":{"linux/amd64":{"file":"agent-linux-amd64","sha256":"` + sha256Hex([]byte("old")) + `"}}}`
	if err := os.WriteFile(filepath.Join(tmpDir, "release.json"), []byte(oldManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	amd64Bytes := []byte("fake-agent-v1.28-amd64-binary")
	arm64Bytes := []byte("fake-agent-v1.28-arm64-binary")
	tamper := false

	manifest128, _ := json.Marshal(agentReleaseManifest{
		Version: "1.28",
		Artifacts: map[string]agentReleaseEntry{
			"linux/amd64": {File: "agent-linux-amd64", SHA256: sha256Hex(amd64Bytes)},
			"linux/arm64": {File: "agent-linux-arm64", SHA256: sha256Hex(arm64Bytes)},
		},
	})

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/PPEELink/releases":
			rels := []githubReleaseRecord{
				{TagName: "v2.0.0", Draft: false, Assets: []githubReleaseAsset{{Name: "release.json", BrowserDownloadURL: srv.URL + "/assets/release.json"}}},
				{TagName: "agent-v1.29", Draft: true, Assets: []githubReleaseAsset{{Name: "release.json", BrowserDownloadURL: srv.URL + "/assets/release.json"}}},
				{TagName: "agent-v1.27", Draft: false, Assets: []githubReleaseAsset{{Name: "release.json", BrowserDownloadURL: srv.URL + "/assets/release.json"}}},
				{
					TagName:     "agent-v1.28",
					HTMLURL:     "https://github.com/example/PPEELink/releases/tag/agent-v1.28",
					PublishedAt: "2026-12-09T03:00:00Z",
					Assets: []githubReleaseAsset{
						{Name: "release.json", BrowserDownloadURL: srv.URL + "/assets/release.json"},
						{Name: "agent-linux-amd64", BrowserDownloadURL: srv.URL + "/assets/agent-linux-amd64"},
						{Name: "agent-linux-arm64", BrowserDownloadURL: srv.URL + "/assets/agent-linux-arm64"},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(rels)
		case "/assets/release.json":
			_, _ = w.Write(manifest128)
		case "/assets/agent-linux-amd64":
			if tamper {
				_, _ = w.Write([]byte("corrupted-bytes"))
				return
			}
			_, _ = w.Write(amd64Bytes)
		case "/assets/agent-linux-arm64":
			_, _ = w.Write(arm64Bytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prevBase := agentReleaseGitHubAPIBase
	agentReleaseGitHubAPIBase = srv.URL
	defer func() { agentReleaseGitHubAPIBase = prevBase }()

	// Reset remote cache before test
	agentReleaseRemoteCacheMu.Lock()
	agentReleaseRemoteCache.info = nil
	agentReleaseRemoteCacheMu.Unlock()

	r := gin.New()
	r.GET("/api/v1/monitors/agent-release/remote", AgentReleaseRemoteStatus)
	r.POST("/api/v1/monitors/agent-release/sync", AgentReleaseSyncFromGitHub)

	// 1. Check remote status: local 1.26 < remote 1.28 => hasUpdate = true
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/monitors/agent-release/remote?refresh=1", nil)
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("remote check status=%d body=%s", w.Code, w.Body.String())
	}
	var statusResp struct {
		Data struct {
			LocalVersion  string `json:"localVersion"`
			RemoteVersion string `json:"remoteVersion"`
			HasUpdate     bool   `json:"hasUpdate"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.Data.LocalVersion != "1.26" || statusResp.Data.RemoteVersion != "1.28" || !statusResp.Data.HasUpdate {
		t.Fatalf("unexpected remote status: %+v", statusResp.Data)
	}

	// 2. Tampered binary must fail SHA256 verification and keep local version at 1.26
	tamper = true
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodPost, "/api/v1/monitors/agent-release/sync", nil))
	if w2.Code == 200 {
		t.Fatalf("expected tampered sync to fail, got 200: %s", w2.Body.String())
	}
	if got := currentAgentReleaseVersion(); got != "1.26" {
		t.Fatalf("local release should stay 1.26 after failed sync, got %s", got)
	}

	// 3. Valid sync updates local release.json and binaries to 1.28
	tamper = false
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodPost, "/api/v1/monitors/agent-release/sync", nil))
	if w3.Code != 200 {
		t.Fatalf("expected valid sync to succeed, got %d: %s", w3.Code, w3.Body.String())
	}
	if got := currentAgentReleaseVersion(); got != "1.28" {
		t.Fatalf("expected local release 1.28 after sync, got %s", got)
	}
	gotBytes, err := os.ReadFile(filepath.Join(tmpDir, "agent-linux-amd64"))
	if err != nil || string(gotBytes) != string(amd64Bytes) {
		t.Fatalf("unexpected synced binary content: err=%v len=%d", err, len(gotBytes))
	}
}
