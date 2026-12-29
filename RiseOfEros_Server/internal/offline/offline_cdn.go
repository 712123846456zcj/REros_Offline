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

func (s *Server) offlineClientAssetDirs() []string {
	var dirs []string
	if dir := os.Getenv("REROS_CLIENT_ASSET_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, filepath.Join(wd, "..", "RiseOfEros_client", "RiseOfEros_Data", "StreamingAssets", "AssetBundles"))
	}
	root := s.offlineStateRoot
	if root == "" {
		root = s.stateDir
	}
	// offlineStateRoot = <package>/RiseOfEros_Server/data/state
	pkgRoot := filepath.Dir(filepath.Dir(filepath.Dir(root)))
	dirs = append(dirs, filepath.Join(pkgRoot, "RiseOfEros_client", "RiseOfEros_Data", "StreamingAssets", "AssetBundles"))
	return dirs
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
	if st, err := os.Stat(file); err != nil || st.IsDir() {
		http.NotFound(w, r)
		return true
	}
	http.ServeFile(w, r, file)
	return true
}
