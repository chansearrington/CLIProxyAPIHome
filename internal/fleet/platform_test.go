package fleet

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRequiredLinuxWorkerWithoutAssetStillReceivesCatalog(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	policy, errStatus := s.Status(ctx)
	if errStatus != nil {
		t.Fatal(errStatus)
	}
	policy.Policy.CatalogSync = true
	if errPolicy := s.SetPolicy(ctx, policy.Policy); errPolicy != nil {
		t.Fatal(errPolicy)
	}
	publishRelease(t, s, "8.0.30")
	plan, errPlan := s.Plan(ctx, testIDs[0], inv("8.0.29"))
	if errPlan != nil || plan.Job == nil || plan.Job.Before.Platform != macPlatform {
		t.Fatalf("Mac worker did not receive a catalog job: %+v, %v", plan.Job, errPlan)
	}
	report(t, s, plan.Job, "success")
	linux := inv("8.0.29")
	linux.Platform = "linux/aarch64"
	plan, errPlan = s.Plan(ctx, testIDs[1], linux)
	if errPlan != nil || plan.Job == nil || plan.Job.Operation != "catalog" {
		t.Fatalf("Linux worker did not receive a catalog job: %+v, %v", plan.Job, errPlan)
	}
	st, _ := s.Status(ctx)
	if st.Rollout != nil || st.Nodes[testIDs[1]].Platform != "linux/arm64" {
		t.Fatal("Linux inventory was not recorded or a Mac-only release was announced")
	}
	report(t, s, plan.Job, "success")
	if errReview := s.Review(ctx, "8.0.30", true); errReview == nil {
		t.Fatal("manual approval bypassed the missing Linux asset")
	}
}

func TestMixedPlatformRolloutPinsEachNodesOwnBinary(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	mac, linux := inv("8.0.29"), inv("8.0.29")
	linux.Platform = "linux/arm64"
	for i, in := range []Inventory{mac, linux} {
		if _, errPlan := s.Plan(ctx, testIDs[i], in); errPlan != nil {
			t.Fatal(errPlan)
		}
	}
	macTarget, linuxTarget := candidate("8.0.30"), candidate("8.0.30")
	linuxTarget.SHA256 = strings.Repeat("d", 64)
	linuxTarget.Size++
	macTarget.PlatformAssets = map[string]Release{"linux/arm64": linuxTarget}
	if errChange := s.change(ctx, func(st *State, now time.Time) error {
		st.Latest = &macTarget
		maybeSchedule(st, now)
		return nil
	}); errChange != nil {
		t.Fatal(errChange)
	}
	st, _ := s.Status(ctx)
	if st.Rollout == nil || st.Rollout.Window == nil {
		t.Fatal("mixed-platform rollout not scheduled")
	}
	advanceWindow(t, s, st.Rollout.Window)
	if errChange := s.change(ctx, func(st *State, _ time.Time) error {
		latest := candidate("8.0.31")
		st.Latest = &latest
		return nil
	}); errChange != nil {
		t.Fatal(errChange)
	}
	for i, in := range []Inventory{mac, linux} {
		want := []Release{macTarget, linuxTarget}[i]
		plan, errPlan := s.Plan(ctx, testIDs[i], in)
		if errPlan != nil || plan.Job == nil || plan.Job.Release == nil || plan.Job.Release.SHA256 != want.SHA256 || plan.Job.Release.Size != want.Size || len(plan.Job.Release.PlatformAssets) != 0 {
			t.Fatalf("wrong pinned worker asset: %+v, %v", plan.Job, errPlan)
		}
		report(t, s, plan.Job, "success")
	}
	linux.Version, linux.SHA256, linux.Size = linuxTarget.Version, linuxTarget.SHA256, linuxTarget.Size
	plan, errPlan := s.Plan(ctx, testIDs[1], linux)
	if errPlan != nil || plan.Accepted == nil || plan.Accepted.SHA256 != linuxTarget.SHA256 || len(plan.VerifiedNodes) != 1 || plan.VerifiedNodes[0] != testIDs[1] {
		t.Fatalf("wrong Linux acceptance: %+v, %v", plan, errPlan)
	}
	optional := inv("8.0.29")
	optional.Platform = "linux/amd64"
	plan, errPlan = s.Plan(ctx, testIDs[2], optional)
	if errPlan != nil || plan.Job != nil || plan.Accepted != nil || plan.Status != "release_asset_unavailable" {
		t.Fatalf("optional Linux worker got another platform's artifact: %+v, %v", plan, errPlan)
	}
}

func TestReleaseVerifiesEachPlatformIndependently(t *testing.T) {
	const version = "8.0.30"
	prefix := releasePrefix + "v" + version + "/"
	bodies := map[string][]byte{}
	assets := []releaseAsset{{Name: "checksums.txt", URL: prefix + "checksums.txt"}}
	for _, suffix := range []string{"darwin_aarch64", "linux_aarch64", "linux_amd64"} {
		name := "CLIProxyAPI_" + version + "_" + suffix + ".tar.gz"
		var archive bytes.Buffer
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		if errWrite := tw.WriteHeader(&tar.Header{Name: "cli-proxy-api", Mode: 0700, Size: int64(len(suffix))}); errWrite != nil {
			t.Fatal(errWrite)
		}
		if _, errWrite := io.WriteString(tw, suffix); errWrite != nil {
			t.Fatal(errWrite)
		}
		if errClose := tw.Close(); errClose != nil {
			t.Fatal(errClose)
		}
		if errClose := gz.Close(); errClose != nil {
			t.Fatal(errClose)
		}
		url := prefix + name
		bodies[url] = archive.Bytes()
		digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
		assets = append(assets, releaseAsset{Name: name, URL: url, Digest: "sha256:" + digest})
		if suffix == "linux_amd64" {
			digest = strings.Repeat("0", 64) // Published but fails verification.
		}
		bodies[prefix+"checksums.txt"] = fmt.Appendf(bodies[prefix+"checksums.txt"], "%s  %s\n", digest, name)
	}
	var errJSON error
	bodies[releaseAPI], errJSON = json.Marshal(map[string]any{"tag_name": "v" + version, "assets": assets})
	if errJSON != nil {
		t.Fatal(errJSON)
	}
	calls := map[string]int{}
	retryURL := ""
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		url := r.URL.String()
		calls[url]++
		if url == retryURL {
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"7200"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		body, ok := bodies[url]
		if !ok {
			t.Fatalf("unexpected fetch: %s", url)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	release, errFetch := fetchStableRelease(context.Background(), client, nil, "linux/arm64", "linux/amd64")
	if errFetch != nil {
		t.Fatal(errFetch)
	}
	for platform, suffix := range map[string]string{macPlatform: "darwin_aarch64", "linux/aarch64": "linux_aarch64"} {
		asset := release.forPlatform(platform)
		if asset == nil || asset.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(suffix))) || !strings.HasSuffix(asset.URL, suffix+".tar.gz") {
			t.Fatalf("%q selected wrong archive: %+v", platform, asset)
		}
	}
	if release.forPlatform("linux/amd64") != nil || release.forPlatform("other/arm64") != nil || calls[prefix+"checksums.txt"] != 1 {
		t.Fatal("returned an unverified platform or fetched the shared checksums twice")
	}
	bodies[releaseAPI], errJSON = json.Marshal(map[string]any{"tag_name": "v" + version, "assets": assets[:3]})
	if errJSON != nil {
		t.Fatal(errJSON)
	}
	if _, errCached := fetchStableRelease(context.Background(), client, &release, "linux/arm64"); errCached != nil || calls[prefix+"checksums.txt"] != 1 {
		t.Fatalf("unchanged verified platforms were not both cached: %v", errCached)
	}

	t.Run("asset rate limit preserves previously verified release", func(t *testing.T) {
		ctx := context.Background()
		s, store := fixture(t)
		publishRelease(t, s, "8.0.29")
		linux := inv("8.0.29")
		linux.Platform = "linux/arm64"
		if _, errPlan := s.Plan(ctx, testIDs[1], linux); errPlan != nil {
			t.Fatal(errPlan)
		}
		if errChange := s.change(ctx, func(st *State, _ time.Time) error {
			st.Nodes["00000000-0000-4000-8000-000000000004"] = NodeState{Inventory: Inventory{Platform: "linux/amd64"}}
			return nil
		}); errChange != nil {
			t.Fatal(errChange)
		}
		bodies[releaseAPI], errJSON = json.Marshal(map[string]any{"tag_name": "v" + version, "assets": assets})
		if errJSON != nil {
			t.Fatal(errJSON)
		}
		store.now = store.now.Add(time.Hour)
		first := store.now
		retryURL = assets[2].URL // Linux arm64.
		amd64Downloads := calls[assets[3].URL]
		s.FetchRelease = func(ctx context.Context) (Release, error) {
			st, errStatus := s.Status(ctx)
			if errStatus != nil {
				return Release{}, errStatus
			}
			return fetchPolicyRelease(ctx, client, st)
		}
		if errCheck := s.Check(ctx); errCheck != nil {
			t.Fatal(errCheck)
		}
		st, _ := s.Status(ctx)
		if st.Latest.Version != "8.0.29" || st.CheckError != "rate_limited" || !st.CheckRetryAt.Equal(first.Add(2*time.Hour)) {
			t.Fatalf("partially fetched release bypassed backoff: latest=%s error=%s retry=%s", st.Latest.Version, st.CheckError, st.CheckRetryAt)
		}
		if st.CheckProgress.forPlatform(macPlatform) == nil || st.CheckProgress.forPlatform(linux.Platform) != nil {
			t.Fatal("Linux download failure discarded verified Mac progress or saved unverified Linux progress")
		}
		if errReview := s.Review(ctx, version, true); errReview == nil {
			t.Fatal("partial check progress was treated as a schedulable candidate")
		}
		before := calls[releaseAPI]
		store.now = first.Add(time.Hour)
		if errCheck := s.Check(ctx); errCheck != nil || calls[releaseAPI] != before {
			t.Fatalf("release check retried before the Linux asset's deadline: %v", errCheck)
		}
		macDownloads := calls[assets[1].URL]
		retryURL = ""
		store.now = first.Add(2 * time.Hour)
		if errCheck := s.Check(ctx); errCheck != nil {
			t.Fatal(errCheck)
		}
		st, _ = s.Status(ctx)
		if st.Latest.Version != version || st.Latest.forPlatform(linux.Platform) == nil || st.CheckProgress != nil ||
			calls[assets[1].URL] != macDownloads || calls[assets[3].URL] != amd64Downloads {
			t.Fatal("retry missed the saved Mac work or fetched an unregistered platform")
		}
	})
}
