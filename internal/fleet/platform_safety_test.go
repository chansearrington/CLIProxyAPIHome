package fleet

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAcceptanceDoesNotAttestUnverifiedOptionalPlatform(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	release := candidate("8.0.30")
	linux := candidate(release.Version)
	linux.SHA256 = strings.Repeat("d", 64)
	release.PlatformAssets = map[string]Release{"linux/arm64": linux}
	mac := Inventory{Platform: macPlatform, Version: release.Version, SHA256: release.SHA256, Size: release.Size}
	if errChange := s.change(ctx, func(st *State, now time.Time) error {
		st.Accepted = &release
		for _, id := range testIDs[:2] {
			st.Nodes[id] = NodeState{Inventory: mac, SeenAt: now}
		}
		return nil
	}); errChange != nil {
		t.Fatal(errChange)
	}
	plan, errPlan := s.Plan(ctx, testIDs[0], mac)
	if errPlan != nil || plan.Accepted == nil || plan.Accepted.SHA256 != release.SHA256 || len(plan.VerifiedNodes) != 2 {
		t.Fatalf("Mac proof changed: %+v, %v", plan, errPlan)
	}
	plan, errPlan = s.Plan(ctx, testIDs[2], Inventory{Platform: "linux/aarch64", Version: linux.Version, SHA256: linux.SHA256, Size: linux.Size})
	if errPlan != nil || plan.Accepted != nil || len(plan.VerifiedNodes) != 0 {
		t.Fatalf("Mac workers attested to a Linux executable: %+v, %v", plan, errPlan)
	}
}

func TestPlatformMustBeReportedOnceBeforeScheduling(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	st, _ := s.Status(ctx)
	for i := 4; i <= 5; i++ {
		st.Policy.Nodes = append(st.Policy.Nodes, NodePolicy{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), Name: "Fixture Mac", Required: i == 4})
	}
	// Four required Macs and one optional Mac, all using an explicit platform.
	st.Policy.Nodes[2].Required = true
	if errPolicy := s.SetPolicy(ctx, st.Policy); errPolicy != nil {
		t.Fatal(errPolicy)
	}
	unknown := inv("8.0.29")
	unknown.Platform = ""
	if _, errPlan := s.Plan(ctx, testIDs[0], unknown); errPlan == nil || errPlan.Error() != "invalid worker inventory" {
		t.Fatalf("new worker silently acquired a platform: %v", errPlan)
	}
	publishRelease(t, s, "8.0.30")
	if errReview := s.Review(ctx, "8.0.30", true); errReview == nil {
		t.Fatal("unknown required platform was treated as Mac")
	}
	for _, node := range st.Policy.Nodes {
		if _, errPlan := s.Plan(ctx, node.ID, inv("8.0.29")); errPlan != nil {
			t.Fatal(errPlan)
		}
		if _, errPlan := s.Plan(ctx, node.ID, unknown); errPlan != nil {
			t.Fatalf("known Mac could not omit its platform: %v", errPlan)
		}
	}
	st, _ = s.Status(ctx)
	if st.Rollout == nil || st.Rollout.Window == nil || len(st.Rollout.Window.Nodes) != 4 {
		t.Fatal("recorded Macs could not schedule a verified Mac release")
	}
}

func TestCatalogJobCanReconcileAcrossAPlatformChange(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	st, _ := s.Status(ctx)
	st.Policy.CatalogSync = true
	if errPolicy := s.SetPolicy(ctx, st.Policy); errPolicy != nil {
		t.Fatal(errPolicy)
	}
	mac := inv("8.0.29")
	first, errPlan := s.Plan(ctx, testIDs[0], mac)
	if errPlan != nil || first.Job == nil || first.Job.Operation != "catalog" {
		t.Fatalf("missing catalog job: %+v, %v", first, errPlan)
	}
	linux := mac
	linux.Platform = "linux/aarch64"
	resumed, errPlan := s.Plan(ctx, testIDs[0], linux)
	if errPlan != nil || resumed.Job == nil || resumed.Job.ID != first.Job.ID || resumed.Job.Token != first.Job.Token {
		t.Fatalf("platform change blocked catalog reconciliation: %+v, %v", resumed, errPlan)
	}
	if errReport := s.Report(ctx, testIDs[0], Result{ID: first.Job.ID, Token: first.Job.Token, Status: "success", Inventory: linux}); errReport != nil {
		t.Fatal(errReport)
	}
	st, _ = s.Status(ctx)
	if st.Active != nil || st.Nodes[testIDs[0]].Platform != "linux/arm64" {
		t.Fatal("catalog receipt did not release lease or retain the new platform")
	}
}

func TestLegacyStateCanRefreshLatestWithoutReplacingHeldPin(t *testing.T) {
	s, store := fixture(t)
	ctx := context.Background()
	legacy := candidate("8.0.30")
	linux := inv("8.0.29")
	linux.Platform = "linux/arm64"
	if errChange := s.change(ctx, func(st *State, now time.Time) error {
		st.Latest = &legacy
		st.Rollout = &Rollout{Release: legacy, Phase: "held"}
		st.Nodes[testIDs[0]] = NodeState{Inventory: inv("8.0.29"), SeenAt: now}
		st.Nodes[testIDs[1]] = NodeState{Inventory: linux, SeenAt: now}
		return nil
	}); errChange != nil {
		t.Fatal(errChange)
	}
	if bytes.Contains(store.raw, []byte(`"platform_assets"`)) {
		t.Fatal("fixture does not match the previous image's schema-1 release shape")
	}
	s = New(store)
	st, errStatus := s.Status(ctx)
	if errStatus != nil || st.Schema != 1 || st.Latest.forPlatform(macPlatform) == nil || st.Latest.forPlatform(linux.Platform) != nil {
		t.Fatalf("failed to read old state without inventing a Linux asset: %+v, %v", st.Latest, errStatus)
	}
	fresh := legacy
	fresh.PlatformAssets = map[string]Release{"linux/arm64": candidate(legacy.Version)}
	s.FetchRelease = func(context.Context) (Release, error) { return fresh, nil }
	if errCheck := s.Check(ctx); errCheck != nil {
		t.Fatal(errCheck)
	}
	st, _ = s.Status(ctx)
	if st.Latest.forPlatform(linux.Platform) == nil || st.Rollout.Release.forPlatform(linux.Platform) != nil {
		t.Fatal("release check did not refresh latest or rewrote the held rollout pin")
	}
	if errReview := s.Review(ctx, legacy.Version, true); errReview == nil {
		t.Fatal("approved a held rollout with a stripped Linux pin")
	}
	plan, errPlan := s.Plan(ctx, testIDs[1], linux)
	if errPlan != nil || plan.Job != nil || plan.Status != "release_asset_unavailable" {
		t.Fatalf("held rollout did not fail safely: %+v, %v", plan, errPlan)
	}
}
