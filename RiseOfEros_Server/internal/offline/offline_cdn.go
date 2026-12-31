package offline

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// offlineCDNMetadata maps the Anvil/ojfn metadata files captured on 2026-12-30
// to filenames under data/offline_cdn. The game asks for these before /login
// when it starts with no network; serving them locally lets the bootstrap
// remote-config and asset-manifest stages complete offline.
var offlineCDNMetadata = map[string]string{
	"config.ds":         "config_ds",
	"avg_asset.ds":      "avg_asset_ds",
	"gameplay_asset.ds": "gameplay_asset_ds",
	"localization.ds":   "localization_ds",
	"settings.ds":       "settings_ds",
	"information.ds":    "information_ds",
	"gamedata.ds":       "gamedata_ds",
	"assets.ds":         "assets_ds",
}

var offlineCDNBlobs = map[string]string{
	"avgAsset.data":      "avgAsset.data",
	"gameplayAsset.data": "gameplayAsset.data",
}

func (s *Server) offlineCDNDir() string {
	if dir := os.Getenv("REROS_OFFLINE_CDN_DIR"); dir != "" {
		return dir
	}
	root := s.offlineStateRoot
	if root == "" {
		root = s.stateDir
	}
	// offlineStateRoot is <data_dir>/state, so its parent is <data_dir>.
	return filepath.Join(filepath.Dir(root), "offline_cdn")
}

// offlinePackageRoot derives the package root from the state directory.
// offlineStateRoot may be relative ("data/state" when the launcher starts the
// server with WorkingDirectory=<package>/RiseOfEros_Server), so normalize it
// to an absolute path before walking up; otherwise ".." collapses to the
// server directory and <pkg>/offline_cache is never found.
func (s *Server) offlinePackageRoot() string {
	root := s.offlineStateRoot
	if root == "" {
		root = s.stateDir
	}
	if root == "" {
		return ""
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	// offlineStateRoot = <package>/RiseOfEros_Server/data/state
	return filepath.Dir(filepath.Dir(filepath.Dir(root)))
}

func (s *Server) offlineClientAssetDirs() []string {
	var dirs []string
	if dir := os.Getenv("REROS_OFFLINE_CACHE_DIR"); dir != "" {
		dirs = append(dirs, filepath.Join(dir, "AssetBundles"))
	}
	pkgRoot := s.offlinePackageRoot()
	// The package's offline_cache is the authoritative hot-update set that
	// matches the local .ds metadata (assets.ds hashes/sizes). Prefer it over
	// LocalLow, which may still hold bundles copied by an older package.
	if pkgRoot != "" {
		dirs = append(dirs, filepath.Join(pkgRoot, "offline_cache", "AssetBundles"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "AppData", "LocalLow", "Pinkcore", "Rise of Eros", "AssetBundles"))
	}
	if dir := os.Getenv("REROS_CLIENT_ASSET_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, filepath.Join(wd, "..", "RiseOfEros_client", "RiseOfEros_Data", "StreamingAssets", "AssetBundles"))
	}
	if pkgRoot != "" {
		dirs = append(dirs, filepath.Join(pkgRoot, "RiseOfEros_client", "RiseOfEros_Data", "StreamingAssets", "AssetBundles"))
	}
	return dirs
}

// ServeOfflineCDN exposes the local CDN files on the plain HTTP management
// listener so UnityWebRequest downloads (which bypass YAHA) also stay local.
func (s *Server) ServeOfflineCDN(w http.ResponseWriter, r *http.Request) bool {
	return s.serveOfflineCDN(w, r)
}

// serveOfflineCDN answers the CDN/ojfn bootstrap and asset-download requests
// from local files. It returns true when it handled the request.
func (s *Server) serveOfflineCDN(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	base := path.Base(p)
	var file string

	switch {
	case strings.HasPrefix(p, "/config/tags/"):
		file = filepath.Join(s.offlineCDNDir(), "config_tags")
	case strings.HasPrefix(p, "/others/tags/"):
		file = filepath.Join(s.offlineCDNDir(), "others_tags")
	case strings.HasPrefix(p, "/win64/tags/"):
		file = filepath.Join(s.offlineCDNDir(), "win64_tags")
	}
	if file == "" {
		if name, ok := offlineCDNMetadata[base]; ok {
			file = filepath.Join(s.offlineCDNDir(), name)
		} else if name, ok := offlineCDNBlobs[base]; ok {
			file = filepath.Join(s.offlineCDNDir(), name)
		} else if strings.HasSuffix(strings.ToLower(base), ".ab") || base == "Manifest.ab" {
			for _, dir := range s.offlineClientAssetDirs() {
				candidate := filepath.Join(dir, base)
				if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
					file = candidate
					break
				}
			}
		}
	}
	if file == "" {
		return false
	}
	st, err := os.Stat(file)
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return true
	}
	if s.log != nil && strings.HasSuffix(strings.ToLower(base), ".ab") {
		s.log.Info("offline cdn asset", "path", p, "file", file, "bytes", st.Size())
	}
	http.ServeFile(w, r, file)
	return true
}
