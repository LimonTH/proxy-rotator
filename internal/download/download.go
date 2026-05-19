package download

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"proxy-rotator/internal/log"
)

func init() {
	proxyFromEnv := os.Getenv("HTTP_PROXY")
	if proxyFromEnv == "" {
		proxyFromEnv = os.Getenv("http_proxy")
	}
	if proxyFromEnv != "" {
		log.Debug("Using HTTP proxy from environment: %s", proxyFromEnv)
	}
}

const (
	githubAPI       = "https://api.github.com/repos/SagerNet/sing-box/releases/latest"
	fallbackVersion = "1.11.8"
	downloadTimeout = 120 * time.Second
)

// ReleaseInfo represents the GitHub API response
type ReleaseInfo struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// ChecksumsResponse is the JSON structure of the checksum file from GitHub releases.
type ChecksumsResponse struct {
	Files map[string]string `json:"files,omitempty"`
}

// EnsureBinary checks if sing-box binary exists at the given path.
func EnsureBinary(cfgPath string) (string, error) {
	if cfgPath != "" && cfgPath != "sing-box" {
		if _, err := os.Stat(cfgPath); err == nil {
			log.Info("Using configured sing-box binary: %s", cfgPath)
			return cfgPath, nil
		}
		log.Debug("Configured binary %q not found, will try to download", cfgPath)
	}

	binDir, err := getBinaryDirectory()
	if err != nil {
		return "", fmt.Errorf("get binary directory: %w", err)
	}

	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", fmt.Errorf("create binary directory: %w", err)
	}

	binName := "sing-box"
	if runtime.GOOS == "windows" {
		binName = "sing-box.exe"
	}
	binPath := filepath.Join(binDir, binName)

	if _, err := os.Stat(binPath); err == nil {
		log.Info("Found sing-box binary: %s", binPath)
		return binPath, nil
	}

	log.Info("sing-box binary not found, downloading for %s/%s...", runtime.GOOS, runtime.GOARCH)
	if err := downloadSingBox(binDir); err != nil {
		return "", fmt.Errorf("download sing-box: %w", err)
	}

	if _, err := os.Stat(binPath); os.IsNotExist(err) {
		return "", fmt.Errorf("binary not found after download at %s", binPath)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(binPath, 0755); err != nil {
			return "", fmt.Errorf("chmod binary: %w", err)
		}
	}

	log.Info("sing-box downloaded and ready at: %s", binPath)
	return binPath, nil
}

// downloadSingBox downloads the correct sing-box release for the current platform.
func downloadSingBox(destDir string) error {
	client := &http.Client{
		Timeout: downloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	}

	release, err := fetchLatestRelease(client)
	if err != nil {
		log.Warn("Failed to fetch latest release: %v, using fallback", err)
		release = &ReleaseInfo{TagName: "v" + fallbackVersion}
	}

	version := strings.TrimPrefix(release.TagName, "v")

	var downloadURL string
	if release != nil && len(release.Assets) > 0 {
		for _, asset := range release.Assets {
			if matchAsset(asset.Name, version) {
				downloadURL = asset.BrowserDownloadURL
				log.Debug("Found matching asset: %s", asset.Name)
				break
			}
		}
	}

	if downloadURL == "" {
		downloadURL = buildDownloadURL(version)
		log.Debug("Constructed download URL: %s", downloadURL)
	}

	archivePath := filepath.Join(destDir, filepath.Base(downloadURL))
	log.Info("Downloading sing-box %s from %s", version, downloadURL)

	if err := downloadFile(client, downloadURL, archivePath); err != nil {
		return fmt.Errorf("download archive: %w", err)
	}

	// Try to verify SHA256 checksum
	checksumURL := buildChecksumURL(version)
	expectedHash, checksumErr := fetchChecksum(client, checksumURL, filepath.Base(downloadURL))
	if checksumErr == nil && expectedHash != "" {
		log.Debug("Verifying SHA256 checksum...")
		if err := verifySHA256(archivePath, expectedHash); err != nil {
			os.Remove(archivePath)
			return fmt.Errorf("SHA256 verification failed: %w", err)
		}
		log.Info("SHA256 checksum verified successfully")
	} else if checksumErr != nil {
		log.Warn("Skipping SHA256 verification: %v", checksumErr)
	}

	log.Info("Extracting sing-box binary...")
	if err := extractBinary(archivePath, destDir); err != nil {
		os.Remove(archivePath)
		return fmt.Errorf("extract binary: %w", err)
	}

	os.Remove(archivePath)
	log.Debug("Cleaned up archive: %s", archivePath)

	return nil
}

// buildChecksumURL constructs the URL for the SHA256 checksum file.
func buildChecksumURL(version string) string {
	base := "https://github.com/SagerNet/sing-box/releases/download"
	archiveName := buildArchivePattern(version)
	return fmt.Sprintf("%s/v%s/%s.sha256sum", base, version, strings.TrimSuffix(archiveName, filepath.Ext(archiveName)))
}

// fetchChecksum downloads the checksum file from GitHub and returns the expected hash for the given archive name.
func fetchChecksum(client *http.Client, checksumURL, archiveName string) (string, error) {
	resp, err := client.Get(checksumURL)
	if err != nil {
		return "", fmt.Errorf("fetch checksum: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum file returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read checksum body: %w", err)
	}

	// The checksum file is in the format: "sha256hash  filename" (one per line)
	lines := strings.Split(string(body), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 && strings.Contains(parts[1], archiveName) {
			return parts[0], nil
		}
	}

	return "", fmt.Errorf("checksum for %q not found in checksum file", archiveName)
}

// verifySHA256 checks that the SHA256 hash of the file matches the expected hash.
func verifySHA256(filePath, expectedHash string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open file for hash: %w", err)
	}
	defer f.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return fmt.Errorf("hash file: %w", err)
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHash, strings.TrimSpace(expectedHash)) {
		return fmt.Errorf("hash mismatch: expected %s, got %s", expectedHash, actualHash)
	}

	return nil
}

// fetchLatestRelease gets the latest sing-box release info from GitHub API.
func fetchLatestRelease(client *http.Client) (*ReleaseInfo, error) {
	req, err := http.NewRequest("GET", githubAPI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "proxy-rotator/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var release ReleaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, err
	}

	return &release, nil
}

// buildArchivePattern creates the expected archive filename for the current platform.
func buildArchivePattern(version string) string {
	goos := runtime.GOOS
	goarch := runtime.GOARCH

	if goarch == "arm" {
		goarch = "armv7"
	}

	if goos == "windows" {
		return fmt.Sprintf("sing-box-%s-%s-%s.zip", version, goos, goarch)
	}
	return fmt.Sprintf("sing-box-%s-%s-%s.tar.gz", version, goos, goarch)
}

// matchAsset checks if the asset name matches our platform.
func matchAsset(name, version string) bool {
	pattern := buildArchivePattern(version)
	return strings.EqualFold(name, pattern) || strings.HasSuffix(strings.ToLower(name), strings.ToLower(pattern))
}

// buildDownloadURL constructs the download URL for the latest release.
func buildDownloadURL(version string) string {
	base := "https://github.com/SagerNet/sing-box/releases/download"
	archiveName := buildArchivePattern(version)
	return fmt.Sprintf("%s/v%s/%s", base, version, archiveName)
}

// downloadFile downloads a file from URL and saves it to the given path with SHA256 verification
func downloadFile(client *http.Client, url, destPath string) error {
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("HTTP GET: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	out, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, hasher), resp.Body)
	if err != nil {
		out.Close()
		os.Remove(destPath)
		return fmt.Errorf("write file: %w", err)
	}
	out.Close()

	hash := hex.EncodeToString(hasher.Sum(nil))
	log.Debug("Downloaded %s (%d bytes, SHA256: %s)", destPath, written, hash)

	return nil
}

// extractBinary extracts the sing-box binary from a tar.gz or zip archive.
func extractBinary(archivePath, destDir string) error {
	if strings.HasSuffix(archivePath, ".zip") {
		return extractZipBinary(archivePath, destDir)
	}
	return extractTarGzBinary(archivePath, destDir)
}

// extractTarGzBinary extracts the sing-box binary from a tar.gz archive.
func extractTarGzBinary(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	binName := "sing-box"
	if runtime.GOOS == "windows" {
		binName = "sing-box.exe"
	}

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("tar read: %w", err)
		}

		baseName := filepath.Base(header.Name)
		if baseName == binName {
			outPath := filepath.Join(destDir, binName)
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				return fmt.Errorf("create binary file %s: %w", outPath, err)
			}

			if _, err := io.Copy(outFile, tr); err != nil {
				outFile.Close()
				return fmt.Errorf("write binary: %w", err)
			}
			outFile.Close()
			return nil
		}
	}

	return fmt.Errorf("binary %q not found in tar.gz archive", binName)
}

// extractZipBinary extracts the sing-box binary from a zip archive.
func extractZipBinary(archivePath, destDir string) error {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer r.Close()

	binName := "sing-box.exe"
	for _, f := range r.File {
		if filepath.Base(f.Name) == binName {
			rc, err := f.Open()
			if err != nil {
				return fmt.Errorf("open file in zip: %w", err)
			}

			outPath := filepath.Join(destDir, binName)
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				rc.Close()
				return fmt.Errorf("create binary file: %w", err)
			}

			if _, err := io.Copy(outFile, rc); err != nil {
				outFile.Close()
				rc.Close()
				return fmt.Errorf("write binary: %w", err)
			}
			outFile.Close()
			rc.Close()
			return nil
		}
	}

	return fmt.Errorf("binary %q not found in zip archive", binName)
}

// getBinaryDirectory returns the directory where sing-box should be stored.
func getBinaryDirectory() (string, error) {
	execPath, err := os.Executable()
	if err == nil {
		execDir := filepath.Dir(execPath)
		testPath := filepath.Join(execDir, ".write_test")
		if f, err := os.Create(testPath); err == nil {
			f.Close()
			os.Remove(testPath)
			return execDir, nil
		}
		log.Debug("Cannot write to executable directory %s, using cache", execDir)
	}

	cacheDir, err := os.UserCacheDir()
	if err == nil {
		binDir := filepath.Join(cacheDir, "proxy-rotator", "bin")
		return binDir, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory: %w", err)
	}
	return cwd, nil
}
