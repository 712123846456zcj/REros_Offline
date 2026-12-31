package offline

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineCDNRootUsesLocalHTTP(t *testing.T) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__offline/cdn_root", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"cdn_domain": "http://127.0.0.1:8080"`) {
		t.Fatalf("cdn_root body = %q", rec.Body.String())
	}
}

func TestServeOfflineCDNServesCachedAssetBundles(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "offline_cache")
	bundleDir := filepath.Join(cacheDir, "AssetBundles")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "sample_hotupdate.ab"), []byte("bundle-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	cdnDir := filepath.Join(root, "offline_cdn")
	if err := os.MkdirAll(cdnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdnDir, "config_ds"), []byte("config-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REROS_OFFLINE_CACHE_DIR", cacheDir)
	t.Setenv("REROS_OFFLINE_CDN_DIR", cdnDir)

	s := &Server{}
	rec := httptest.NewRecorder()
	if !s.ServeOfflineCDN(rec, httptest.NewRequest(http.MethodGet, "/win64/d8/sample_hotupdate.ab", nil)) {
		t.Fatal("hot-update bundle was not handled")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "bundle-bytes" {
		t.Fatalf("bundle response = %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	if !s.ServeOfflineCDN(rec, httptest.NewRequest(http.MethodGet, "/config/09/abc/config.ds", nil)) {
		t.Fatal("config.ds was not handled")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "config-bytes" {
		t.Fatalf("metadata response = %d %q", rec.Code, rec.Body.String())
	}
}

func writeBundle(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The launcher starts the server with WorkingDirectory=<pkg>/RiseOfEros_Server
// and config data_dir "../data" relative to configs/, so offlineStateRoot is
// the relative path "data/state". The package's offline_cache must still be
// found (previously filepath.Dir collapsed to "." and only LocalLow/old
// StreamingAssets remained, causing VERIFY_RESPONSE_ERROR).
func TestServeOfflineCDNPackageCacheWithRelativeStateRoot(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	serverDir := filepath.Join(pkg, "RiseOfEros_Server")
	if err := os.MkdirAll(filepath.Join(serverDir, "data", "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeBundle(t, filepath.Join(pkg, "offline_cache", "AssetBundles"), "assetbundle_lookup_table.ab", "hotupdate-new")
	writeBundle(t, filepath.Join(pkg, "RiseOfEros_client", "RiseOfEros_Data", "StreamingAssets", "AssetBundles"), "assetbundle_lookup_table.ab", "builtin-old")
	emptyHome := filepath.Join(root, "home")
	if err := os.MkdirAll(emptyHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", emptyHome)
	t.Setenv("HOME", emptyHome)
	t.Setenv("REROS_OFFLINE_CACHE_DIR", "")
	t.Setenv("REROS_CLIENT_ASSET_DIR", "")

	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(serverDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldwd) })

	s := &Server{stateDir: filepath.Join("data", "state"), offlineStateRoot: filepath.Join("data", "state")}
	rec := httptest.NewRecorder()
	if !s.ServeOfflineCDN(rec, httptest.NewRequest(http.MethodGet, "/win64/ef/d33f69aedcbd4489322d2754c264700bb5bf0b/assetbundle_lookup_table.ab", nil)) {
		t.Fatal("lookup table was not handled")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "hotupdate-new" {
		t.Fatalf("lookup response = %d %q, want package offline_cache copy", rec.Code, rec.Body.String())
	}
}

func TestServeOfflineCDNPreferPackageCacheOverStaleLocalLow(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	writeBundle(t, filepath.Join(pkg, "offline_cache", "AssetBundles"), "assetbundle_lookup_table.ab", "hotupdate-new")
	serverDir := filepath.Join(pkg, "RiseOfEros_Server")
	if err := os.MkdirAll(filepath.Join(serverDir, "data", "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	writeBundle(t, filepath.Join(home, "AppData", "LocalLow", "Pinkcore", "Rise of Eros", "AssetBundles"), "assetbundle_lookup_table.ab", "stale-local")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("REROS_OFFLINE_CACHE_DIR", "")
	t.Setenv("REROS_CLIENT_ASSET_DIR", "")

	s := &Server{stateDir: filepath.Join(serverDir, "data", "state"), offlineStateRoot: filepath.Join(serverDir, "data", "state")}
	rec := httptest.NewRecorder()
	if !s.ServeOfflineCDN(rec, httptest.NewRequest(http.MethodGet, "/win64/ef/d33f69aedcbd4489322d2754c264700bb5bf0b/assetbundle_lookup_table.ab", nil)) {
		t.Fatal("lookup table was not handled")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "hotupdate-new" {
		t.Fatalf("lookup response = %d %q, want package offline_cache copy", rec.Code, rec.Body.String())
	}
}

func TestServeOfflineCDNFallsBackToLocalLow(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	serverDir := filepath.Join(pkg, "RiseOfEros_Server")
	if err := os.MkdirAll(filepath.Join(serverDir, "data", "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pkg, "offline_cache", "AssetBundles"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	writeBundle(t, filepath.Join(home, "AppData", "LocalLow", "Pinkcore", "Rise of Eros", "AssetBundles"), "only_in_local.ab", "local-only")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("REROS_OFFLINE_CACHE_DIR", "")
	t.Setenv("REROS_CLIENT_ASSET_DIR", "")

	s := &Server{stateDir: filepath.Join(serverDir, "data", "state"), offlineStateRoot: filepath.Join(serverDir, "data", "state")}
	rec := httptest.NewRecorder()
	if !s.ServeOfflineCDN(rec, httptest.NewRequest(http.MethodGet, "/win64/ef/aa/only_in_local.ab", nil)) {
		t.Fatal("bundle was not handled")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "local-only" {
		t.Fatalf("bundle response = %d %q", rec.Code, rec.Body.String())
	}
}
