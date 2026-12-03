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
	s, store := fixture(t)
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
	report(t, s, first.Job, "success")
	store.now = store.now.Add(time.Hour)
	first, errPlan = s.Plan(ctx, testIDs[0], mac)
	if errPlan != nil || first.Job == nil || first.Job.Operation != "catalog" {
		t.Fatalf("missing second Mac catalog job: %+v, %v", first, errPlan)
	}
	linux := mac
	linux.Platform = "linux/aarch64"
	resumed, errPlan := s.Plan(ctx, testIDs[0], linux)
	if errPlan != nil || resumed.Job == nil || resumed.Job.ID != first.Job.ID || resumed.Job.Token != first.Job.Token {
		t.Fatalf("platform change blocked catalog reconciliation: %+v, %v", resumed, errPlan)
	}
	st, _ = s.Status(ctx)
	beforeReport := st.Nodes[testIDs[0]]
	if errReport := s.Report(ctx, testIDs[0], Result{ID: first.Job.ID, Token: first.Job.Token, Status: "success", Inventory: mac}); errReport != nil {
		t.Fatal(errReport)
	}
	st, _ = s.Status(ctx)
	afterReport := st.Nodes[testIDs[0]]
	if st.Active != nil || afterReport.Platform != "linux/arm64" {
		t.Fatal("catalog receipt did not release lease or retain the new platform")
	}
	next, errPlan := s.Plan(ctx, testIDs[0], linux)
	if beforeReport.CatalogHash != "" || !beforeReport.CatalogAt.IsZero() || afterReport.CatalogHash != "" || !afterReport.CatalogAt.IsZero() ||
		errPlan != nil || next.Job == nil || next.Job.Operation != "catalog" || next.Job.ID == first.Job.ID {
		t.Fatalf("previous platform's catalog receipt prevented a new catalog job: %+v, %v", next, errPlan)
	}
}

func TestLegacyStateCanRefreshLatestWithoutReplacingHeldPin(t *testing.T) {
	s, store := fixture(t)
	ctx := context.Background()
	version := "8.0.30"
	mixedRelease := func(version string) Release {
		mac, linux := candidate(version), candidate(version)
		linux.SHA256 = strings.Repeat("d", 64)
		mac.PlatformAssets = map[string]Release{"linux/arm64": linux}
		return mac
	}
	mac, linux := inv("8.0.29"), inv("8.0.29")
	linux.Platform = "linux/arm64"
	known := []Inventory{mac, linux}
	for i, inventory := range known {
		if _, errPlan := s.Plan(ctx, testIDs[i], inventory); errPlan != nil {
			t.Fatal(errPlan)
		}
	}
	fresh := mixedRelease(version)
	s.FetchRelease = func(context.Context) (Release, error) { return fresh, nil }
	if errCheck := s.Check(ctx); errCheck != nil {
		t.Fatal(errCheck)
	}
	if _, errPlan := s.Plan(ctx, testIDs[0], mac); errPlan != nil {
		t.Fatal(errPlan)
	}
	st, _ := s.Status(ctx)
	if st.Rollout == nil || st.Rollout.Phase != "upgrade" || st.Active != nil {
		t.Fatal("fixture must have an upgrade in progress between jobs")
	}
	if errHold := s.Review(ctx, version, false); errHold != nil {
		t.Fatal(errHold)
	}
	st, _ = s.Status(ctx)
	if st.Rollout.Phase != "held" || st.Active != nil {
		t.Fatal("upgrade not held before downgrade")
	}
	policy := st.Policy
	policy.Enabled = false
	if errPause := s.SetPolicy(ctx, policy); errPause != nil {
		t.Fatal(errPause)
	}
	macOnly := policy
	macOnly.Nodes = []NodePolicy{policy.Nodes[0], policy.Nodes[2]}
	if errRemove := s.SetPolicy(ctx, macOnly); errRemove != nil {
		t.Fatal(errRemove)
	}
	if errChange := s.change(ctx, func(st *State, _ time.Time) error {
		st.Latest.PlatformAssets = nil
		st.Rollout.Release.PlatformAssets = nil
		return nil
	}); errChange != nil {
		t.Fatal(errChange)
	}
	if bytes.Contains(store.raw, []byte(`"platform_assets"`)) {
		t.Fatal("fixture does not match the previous image's schema-1 release shape")
	}
	s = New(store)
	s.Announce = func(context.Context, string, Notice) error { return nil }
	st, errStatus := s.Status(ctx)
	if errStatus != nil || st.Schema != 1 || st.Latest.forPlatform(macPlatform) == nil || st.Latest.forPlatform(linux.Platform) != nil {
		t.Fatalf("failed to read old state without inventing a Linux asset: %+v, %v", st.Latest, errStatus)
	}
	if st.Policy.Enabled || registered(st.Policy, testIDs[1]) || st.Active != nil || st.Rollout.Phase != "held" {
		t.Fatal("downgrade preconditions did not survive the old-image rewrite")
	}
	if errRestore := s.SetPolicy(ctx, policy); errRestore != nil {
		t.Fatal(errRestore)
	}
	s.FetchRelease = func(context.Context) (Release, error) { return fresh, nil }
	if errCheck := s.Check(ctx); errCheck != nil {
		t.Fatal(errCheck)
	}
	st, _ = s.Status(ctx)
	if st.Latest.forPlatform(linux.Platform) == nil || st.Rollout.Release.forPlatform(linux.Platform) != nil {
		t.Fatal("release check did not refresh latest or rewrote the held rollout pin")
	}
	policy.Enabled = true
	if errEnable := s.SetPolicy(ctx, policy); errEnable != nil {
		t.Fatal(errEnable)
	}
	if errReview := s.Review(ctx, version, true); errReview == nil {
		t.Fatal("approved a held rollout with a stripped Linux pin")
	}
	plan, errPlan := s.Plan(ctx, testIDs[1], linux)
	if errPlan != nil || plan.Job != nil || plan.Status != "release_asset_unavailable" {
		t.Fatalf("held rollout did not fail safely: %+v, %v", plan, errPlan)
	}
	if plan, errPlan = s.Plan(ctx, testIDs[0], mac); errPlan != nil || plan.Job != nil || plan.Status != "current" {
		t.Fatalf("held pin incorrectly blocked the Mac: %+v, %v", plan, errPlan)
	}

	fresh = mixedRelease("8.0.31")
	if errCheck := s.Check(ctx); errCheck != nil {
		t.Fatal(errCheck)
	}
	if errReview := s.Review(ctx, fresh.Version, true); errReview != nil {
		t.Fatal(errReview)
	}
	st, _ = s.Status(ctx)
	advanceWindow(t, s, st.Rollout.Window)
	for i, inventory := range known {
		plan, errPlan := s.Plan(ctx, testIDs[i], inventory)
		asset := fresh.forPlatform(inventory.Platform)
		if errPlan != nil || plan.Job == nil || plan.Job.Release == nil || plan.Job.Release.Version != asset.Version || plan.Job.Release.SHA256 != asset.SHA256 {
			t.Fatalf("wrong platform asset after recovery: %+v, %v", plan, errPlan)
		}
		report(t, s, plan.Job, "success")
	}
	st, _ = s.Status(ctx)
	if st.Rollout.Phase != "complete" || st.Active != nil {
		t.Fatal("replacement rollout did not complete")
	}
}
