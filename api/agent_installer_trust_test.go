package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignedFirstInstallVerifiesReleaseAndTransport(t *testing.T) {
	digest := setupAgentRelease(t)
	t.Setenv("PPEELINK_AGENT_PUBLIC_KEY_FILE", "")
	if _, err := signedAgentInstaller("https://panel.example/base", "fixture-token", "agent"); err == nil {
		t.Fatal("first install advertised without a trusted publisher key")
	}
	dir := os.Getenv("PPEELINK_AGENT_RELEASE_DIR")
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubfile := filepath.Join(t.TempDir(), "release-publisher.pub")
	if err := os.WriteFile(pubfile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PPEELINK_AGENT_PUBLIC_KEY_FILE", pubfile)
	manifest := filepath.Join(dir, "release.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest+".sig", ed25519.Sign(key, raw), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := signedAgentInstaller("http://panel.example", "fixture-token", "agent"); err == nil {
		t.Fatal("insecure transport accepted")
	}
	script, err := signedAgentInstaller("https://panel.example/base", "fixture-token", "agent")
	if err != nil {
		t.Fatal(err)
	}
	verification := strings.Index(script, "sha256sum -c")
	replacement := strings.Index(script, "mv -f")
	if verification < 0 || replacement <= verification || !strings.Contains(script, digest) {
		t.Fatal("expected checksum from signed manifest before binary replacement")
	}
	if err := os.WriteFile(manifest, append(raw, ' '), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := signedAgentInstaller("https://panel.example/base", "fixture-token", "agent"); err == nil {
		t.Fatal("modified manifest accepted")
	}
}

func TestAgentDigestCacheRevalidatesAfterReplace(t *testing.T) {
	sha := setupAgentRelease(t)
	t.Setenv("PPEELINK_AGENT_PUBLIC_KEY_FILE", "")
	if digest := agentArtifactHash("amd64"); digest != sha {
		t.Fatal("published fixture did not validate")
	}
	name := filepath.Join(os.Getenv("PPEELINK_AGENT_RELEASE_DIR"), "agent-linux-amd64")
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	incoming := name + ".incoming"
	if err := os.WriteFile(incoming, []byte(strings.Repeat("x", int(info.Size()))), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(incoming, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(incoming, name); err != nil {
		t.Fatal(err)
	}
	if digest := agentArtifactHash("amd64"); digest != "" {
		t.Fatal("polling trusted a replaced release just because size and modtime matched")
	}
}
