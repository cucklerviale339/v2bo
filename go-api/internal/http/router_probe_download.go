package httpapi

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"forest/go-api/internal/config"
)

var probeInstallToken = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,512}$`)

func handleProbeInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	apiURL, token, interval, ok := probeInstallParameters(r)
	if !ok {
		http.Error(w, "invalid probe installation parameters", http.StatusBadRequest)
		return
	}
	downloadBase := strings.TrimRight(apiURL, "/") + "/api/v1/probe/download/linux"
	localHTTPFlag := ""
	if strings.HasPrefix(apiURL, "http://") {
		localHTTPFlag = " -allow-local-http"
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(strings.NewReplacer(
		"@@API_URL@@", shellQuote(apiURL), "@@TOKEN@@", shellQuote(token),
		"@@INTERVAL@@", strconv.Itoa(interval), "@@DOWNLOAD@@", shellQuote(downloadBase),
		"@@INSTANCE@@", probeInstanceID(apiURL), "@@LOCAL@@", localHTTPFlag,
	).Replace(probeInstallScript)))
}

func probeInstallParameters(r *http.Request) (string, string, int, bool) {
	apiURL, err := url.ParseRequestURI(r.URL.Query().Get("api_url"))
	if err != nil || apiURL.Hostname() == "" || apiURL.ForceQuery || (apiURL.Scheme != "http" && apiURL.Scheme != "https") || apiURL.User != nil || apiURL.RawQuery != "" || apiURL.Fragment != "" || strings.ContainsAny(apiURL.String(), "'\"\\\r\n") {
		return "", "", 0, false
	}
	if apiURL.Scheme == "http" && apiURL.Hostname() != "localhost" && apiURL.Hostname() != "127.0.0.1" && apiURL.Hostname() != "::1" {
		return "", "", 0, false
	}
	if port := apiURL.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", "", 0, false
		}
	}
	token := r.URL.Query().Get("token")
	if !probeInstallToken.MatchString(token) {
		return "", "", 0, false
	}
	interval := 30
	if raw := r.URL.Query().Get("interval"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 3600 {
			return "", "", 0, false
		}
		interval = parsed
	}
	return strings.TrimRight(apiURL.String(), "/"), token, interval, true
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func handleProbeDownload(w http.ResponseWriter, r *http.Request, cfg config.Config) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name, ok := map[string]string{
		"/api/v1/probe/download/linux/amd64":        "forest-probe-linux-amd64",
		"/api/v1/probe/download/linux/arm64":        "forest-probe-linux-arm64",
		"/api/v1/probe/download/linux/amd64.sha256": "forest-probe-linux-amd64.sha256",
		"/api/v1/probe/download/linux/arm64.sha256": "forest-probe-linux-arm64.sha256",
	}[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(cfg.ProbeStorageDir, name)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeFile(w, r, path)
}

// One identity per panel endpoint on the host. Names and tokens can change;
// different ports or path prefixes on the same reverse proxy must not collide.
func probeInstanceID(raw string) string {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	digest := sha256.Sum256([]byte(u.String()))
	return fmt.Sprintf("%x", digest[:10])
}

//go:embed forest-probe-install.sh
var probeInstallScript string
