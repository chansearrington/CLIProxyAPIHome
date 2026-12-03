package fleet

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

const releaseAPI = "https://api.github.com/repos/router-for-me/CLIProxyAPI/releases/latest"
const releasePrefix = "https://github.com/router-for-me/CLIProxyAPI/releases/download/"

const macPlatform = "darwin/arm64"

func canonicalPlatform(platform string) string {
	switch platform {
	case macPlatform:
		return macPlatform
	case "linux/arm64", "linux/aarch64":
		return "linux/arm64"
	case "linux/amd64", "linux/x86_64":
		return "linux/amd64"
	default:
		return ""
	}
}

// forPlatform selects a verified binary, never a different platform's fallback.
func (r *Release) forPlatform(platform string) *Release {
	if r == nil {
		return nil
	}
	platform = canonicalPlatform(platform)
	if platform == "" {
		return nil
	}
	asset := r.PlatformAssets[platform]
	if platform == macPlatform {
		asset = *r
	}
	if asset.Version != r.Version || !hashPattern.MatchString(asset.SHA256) || !hashPattern.MatchString(asset.ArchiveSHA256) || asset.Size <= 0 {
		return nil
	}
	asset.PlatformAssets = nil
	return &asset
}

type releaseAsset struct {
	Name      string    `json:"name"`
	URL       string    `json:"browser_download_url"`
	Digest    string    `json:"digest"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ReleaseCheckError struct {
	Code       string
	RetryAt    time.Time
	ResetAt    time.Time
	RetryAfter time.Duration
}

func (e *ReleaseCheckError) Error() string { return e.Code }

func releaseHTTPError(response *http.Response) *ReleaseCheckError {
	failure := &ReleaseCheckError{Code: fmt.Sprintf("release_http_%d", response.StatusCode)}
	if response.StatusCode == http.StatusTooManyRequests || (response.StatusCode == http.StatusForbidden && (response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "")) {
		failure.Code = "rate_limited"
		failure.RetryAfter = time.Hour
	}
	if reset, errReset := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64); errReset == nil && failure.Code == "rate_limited" {
		failure.ResetAt = time.Unix(reset, 0).UTC()
		failure.RetryAt = failure.ResetAt.Add(time.Minute)
		failure.RetryAfter = 0
	}
	if retry, errRetry := strconv.Atoi(response.Header.Get("Retry-After")); errRetry == nil && retry > 0 {
		if retry > 6*60*60 {
			retry = 6 * 60 * 60
		}
		failure.RetryAfter = time.Duration(retry) * time.Second
	} else if deadline, errDeadline := http.ParseTime(response.Header.Get("Retry-After")); errDeadline == nil && deadline.After(failure.RetryAt) {
		failure.RetryAt = deadline
	}
	return failure
}

// FetchStableRelease verifies the official archive and derives its binary hash without executing it.
func FetchStableRelease(ctx context.Context) (Release, error) {
	return fetchStableRelease(ctx, &http.Client{Timeout: 2 * time.Minute}, nil)
}

func fetchPolicyRelease(ctx context.Context, client *http.Client, st State) (Release, error) {
	platforms := make([]string, 0, len(st.Policy.Nodes))
	for _, node := range st.Policy.Nodes {
		platforms = append(platforms, canonicalPlatform(st.Nodes[node.ID].Platform))
	}
	previous := st.Latest
	if st.CheckProgress != nil {
		previous = st.CheckProgress
	}
	return fetchStableRelease(ctx, client, previous, platforms...)
}

func fetchStableRelease(ctx context.Context, client *http.Client, previous *Release, platforms ...string) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel() // Keep the whole fetch inside the shared three-minute lease.
	read := func(url string, limit int64) ([]byte, error) {
		request, errRequest := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if errRequest != nil {
			return nil, errRequest
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		response, errResponse := client.Do(request)
		if errResponse != nil {
			return nil, &ReleaseCheckError{Code: "release_network_error"}
		}
		defer func() {
			if errClose := response.Body.Close(); errClose != nil {
				log.WithError(errClose).Debug("fleet release response close failed")
			}
		}()
		if response.StatusCode != http.StatusOK {
			return nil, releaseHTTPError(response)
		}
		data, errRead := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if errRead != nil {
			return nil, &ReleaseCheckError{Code: "release_response_read_failed"}
		}
		if int64(len(data)) > limit {
			return nil, &ReleaseCheckError{Code: "release_response_too_large"}
		}
		return data, nil
	}
	raw, errRead := read(releaseAPI, 4<<20)
	if errRead != nil {
		return Release{}, errRead
	}
	var release struct {
		Tag        string         `json:"tag_name"`
		Prerelease bool           `json:"prerelease"`
		Draft      bool           `json:"draft"`
		Assets     []releaseAsset `json:"assets"`
	}
	if errDecode := json.Unmarshal(raw, &release); errDecode != nil {
		return Release{}, &ReleaseCheckError{Code: "invalid_release_json"}
	}
	version := strings.TrimPrefix(release.Tag, "v")
	if release.Draft || release.Prerelease || !versionPattern.MatchString(version) {
		return Release{}, &ReleaseCheckError{Code: "release_is_not_stable"}
	}
	assets := make(map[string]releaseAsset, len(release.Assets))
	for _, asset := range release.Assets {
		assets[asset.Name] = asset
	}
	prefix := releasePrefix + release.Tag + "/"
	checksURL := assets["checksums.txt"].URL
	var errAssetRead error
	readAsset := func(url string, limit int64) ([]byte, error) {
		data, errRead := read(url, limit)
		errAssetRead = errRead
		return data, errRead
	}
	readChecks := sync.OnceValues(func() ([]byte, error) {
		return readAsset(checksURL, 1<<20)
	})
	result := Release{Version: version}
	var firstError error
	for _, platform := range []struct{ id, suffix string }{
		{macPlatform, "darwin_aarch64"}, {"linux/arm64", "linux_aarch64"}, {"linux/amd64", "linux_amd64"},
	} {
		if platform.id != macPlatform && !slices.Contains(platforms, platform.id) {
			continue
		}
		name := "CLIProxyAPI_" + version + "_" + platform.suffix + ".tar.gz"
		asset, ok := assets[name]
		if !ok {
			continue
		}
		if asset.URL != prefix+name || checksURL != prefix+"checksums.txt" {
			if firstError == nil {
				firstError = &ReleaseCheckError{Code: "unexpected_release_asset_origin"}
			}
			continue
		}
		verified, errVerify := verifyReleaseAsset(version, asset, previous.forPlatform(platform.id), readChecks, readAsset)
		if errAssetRead != nil {
			// A failed download is not evidence that a platform was omitted from the release.
			return result, errAssetRead
		}
		if errVerify != nil {
			if firstError == nil {
				firstError = errVerify
			}
			continue
		}
		if platform.id == macPlatform {
			result = verified
		} else {
			if result.PlatformAssets == nil {
				result.PlatformAssets = map[string]Release{}
			}
			result.PlatformAssets[platform.id] = verified
		}
	}
	if result.SHA256 != "" || len(result.PlatformAssets) > 0 {
		return result, nil
	}
	if firstError != nil {
		return Release{}, firstError
	}
	return Release{}, &ReleaseCheckError{Code: "release_asset_unavailable"}
}

func verifyReleaseAsset(version string, asset releaseAsset, previous *Release, readChecks func() ([]byte, error), read func(string, int64) ([]byte, error)) (Release, error) {
	if previous != nil && previous.Version == version && previous.URL == asset.URL {
		sameDigest := asset.Digest == "sha256:"+previous.ArchiveSHA256
		sameMetadata := asset.Digest == "" && asset.Size > 0 && asset.Size == previous.ArchiveSize && !asset.UpdatedAt.IsZero() && asset.UpdatedAt.Equal(previous.AssetUpdatedAt)
		if sameDigest || sameMetadata {
			return *previous, nil
		}
	}
	checks, errChecks := readChecks()
	if errChecks != nil {
		return Release{}, errChecks
	}
	expected := ""
	for _, line := range strings.Split(string(checks), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 2 && parts[1] == asset.Name {
			expected = parts[0]
		}
	}
	if !hashPattern.MatchString(expected) {
		return Release{}, &ReleaseCheckError{Code: "archive_checksum_missing"}
	}
	archive, errArchive := read(asset.URL, 256<<20)
	if errArchive != nil {
		return Release{}, errArchive
	}
	sum := sha256.Sum256(archive)
	actual := hex.EncodeToString(sum[:])
	if actual != expected || (asset.Digest != "" && asset.Digest != "sha256:"+actual) {
		return Release{}, &ReleaseCheckError{Code: "archive_checksum_mismatch"}
	}
	zipped, errZip := gzip.NewReader(bytes.NewReader(archive))
	if errZip != nil {
		return Release{}, &ReleaseCheckError{Code: "invalid_release_archive"}
	}
	defer func() {
		if errClose := zipped.Close(); errClose != nil {
			log.WithError(errClose).Debug("fleet release archive close failed")
		}
	}()
	reader := tar.NewReader(zipped)
	for {
		header, errNext := reader.Next()
		if errNext == io.EOF {
			break
		}
		if errNext != nil {
			return Release{}, &ReleaseCheckError{Code: "invalid_release_archive"}
		}
		if header.Typeflag != tar.TypeReg || path.Base(header.Name) != "cli-proxy-api" {
			continue
		}
		if header.Size <= 0 || header.Size > 256<<20 {
			return Release{}, &ReleaseCheckError{Code: "invalid_binary_size"}
		}
		hash := sha256.New()
		size, errCopy := io.Copy(hash, io.LimitReader(reader, header.Size+1))
		if errCopy != nil {
			return Release{}, &ReleaseCheckError{Code: "release_binary_read_failed"}
		}
		if size != header.Size {
			return Release{}, &ReleaseCheckError{Code: "binary_size_mismatch"}
		}
		return Release{Version: version, URL: asset.URL, ArchiveSHA256: actual, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: size, ArchiveSize: asset.Size, AssetUpdatedAt: asset.UpdatedAt}, nil
	}
	return Release{}, &ReleaseCheckError{Code: "binary_missing_from_release_archive"}
}
